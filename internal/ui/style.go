package ui

import (
	"fmt"
	"io"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/redact"
	"golang.org/x/term"
)

const (
	ansiReset   = "\x1b[0m"
	ansiBold    = "\x1b[1m"
	ansiDim     = "\x1b[2m"
	ansiRed     = "\x1b[31m"
	ansiGreen   = "\x1b[32m"
	ansiYellow  = "\x1b[33m"
	ansiCyan    = "\x1b[36m"
	ansiBoldCyn = "\x1b[1;36m"
	ansiBoldGrn = "\x1b[1;32m"
	ansiBoldYel = "\x1b[1;33m"
	ansiBoldRed = "\x1b[1;31m"
	ansiBoldWht = "\x1b[1;37m"

	defaultCardRuleWidth = 58
	defaultBoxMaxOuter   = 120
	minBoxOuterWidth     = 28
	minBoxInnerWidth     = 22
	clearScreenSeq       = "\x1b[3J\x1b[2J\x1b[H"
)

type cardBufLine struct {
	text       string
	hangIndent int
	blank      bool
	divider    bool
}

type boxSpec struct {
	title       string
	titleColor  string
	borderColor string
	maxOuter    int
	leadNewline bool
	lines       []cardBufLine
}

type StatusKind string

const (
	StatusOK    StatusKind = "ok"
	StatusWarn  StatusKind = "warn"
	StatusFail  StatusKind = "fail"
	StatusInfo  StatusKind = "info"
	StatusMuted StatusKind = "muted"
)

type CardRow struct {
	Label   string
	Value   string
	Status  StatusKind
	Subtext string
}

type MenuTier string

const (
	MenuTierDefault   MenuTier = ""
	MenuTierPrimary   MenuTier = "primary"
	MenuTierSecondary MenuTier = "secondary"
	MenuTierMuted     MenuTier = "muted"
)

type MenuItem struct {
	Key           string
	Title         string
	Desc          string
	Badge         string
	BadgeStatus   StatusKind
	Tier          MenuTier
	SpaceBefore   bool
	DividerBefore bool
}

func isNoColorEnv() bool {
	if _, ok := os.LookupEnv("NO_COLOR"); ok {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(os.Getenv("TERM")), "dumb")
}

func isWriterTTY(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

func (p *Printer) RichStyle() bool {
	if p == nil {
		return false
	}
	if p.ForceRichStyle != nil {
		return *p.ForceRichStyle
	}
	if isNoColorEnv() {
		return false
	}
	if p.IsOutTTYFunc != nil {
		return p.IsOutTTYFunc()
	}
	return isWriterTTY(p.Out)
}

func (p *Printer) CanClearScreen() bool {
	if p == nil || p.Out == nil {
		return false
	}
	if p.ForceClearScreen != nil {
		return *p.ForceClearScreen
	}
	if !p.RichStyle() {
		return false
	}
	if p.IsOutTTYFunc == nil || !p.IsOutTTYFunc() {
		return false
	}
	if os.Getenv("AGENT_ONBOARD_NO_CLEAR") == "1" {
		return false
	}
	return isOutputVTEnabled()
}

func (p *Printer) ClearScreen() {
	if !p.CanClearScreen() {
		return
	}
	_, _ = io.WriteString(p.Out, clearScreenSeq)
	p.justCleared = true
}

func (p *Printer) consumeJustCleared() bool {
	if p == nil || !p.justCleared {
		return false
	}
	p.justCleared = false
	return true
}

func (p *Printer) trimJustClearedLeadingNewline(s string) string {
	if !p.consumeJustCleared() {
		return s
	}
	return strings.TrimPrefix(s, "\n")
}

func maxBoxOuterForWriter(w io.Writer) int {
	if f, ok := w.(*os.File); ok {
		if cols, _, err := term.GetSize(int(f.Fd())); err == nil && cols > 0 {
			return max(cols-1, minBoxOuterWidth)
		}
	}
	return defaultBoxMaxOuter
}

func (p *Printer) maxBoxOuterWidth() int {
	if p != nil && p.TermWidthFunc != nil {
		if cols := p.TermWidthFunc(); cols > 0 {
			return max(cols-1, minBoxOuterWidth)
		}
	}
	if p != nil {
		return maxBoxOuterForWriter(p.Out)
	}
	return defaultBoxMaxOuter
}

func (p *Printer) statusIcon(kind StatusKind) string {
	if !p.RichStyle() {
		switch kind {
		case StatusOK:
			return i18n.T("[通过]", "[OK]")
		case StatusWarn:
			return i18n.T("[提示]", "[WARN]")
		case StatusFail:
			return i18n.T("[不通过]", "[FAIL]")
		case StatusMuted:
			return i18n.T("[未配置]", "[UNSET]")
		default:
			return "•"
		}
	}
	switch kind {
	case StatusOK:
		return ansiBoldGrn + "✓" + ansiReset
	case StatusWarn:
		return ansiBoldYel + "⚠" + ansiReset
	case StatusFail:
		return ansiBoldRed + "✗" + ansiReset
	case StatusMuted:
		return ansiDim + "○" + ansiReset
	default:
		return ansiCyan + "●" + ansiReset
	}
}

func (p *Printer) badgeText(badge string, kind StatusKind) string {
	if strings.TrimSpace(badge) == "" {
		return ""
	}
	if !p.RichStyle() {
		return "[" + badge + "]"
	}
	color := ansiCyan
	switch kind {
	case StatusOK:
		color = ansiGreen
	case StatusWarn:
		color = ansiYellow
	case StatusFail:
		color = ansiRed
	case StatusMuted:
		color = ansiDim
	}
	return color + "[" + badge + "]" + ansiReset
}

func (p *Printer) cardBar() string {
	if !p.RichStyle() {
		return "  "
	}
	return ansiCyan + "│" + ansiReset + "  "
}

func (p *Printer) ruleFill(title string, totalWidth int) string {
	if totalWidth <= 0 {
		totalWidth = defaultCardRuleWidth
	}
	return strings.Repeat("─", max(totalWidth-displayWidth(title)-4, 6))
}

func (p *Printer) CardStart(title string) {
	safeTitle := redact.ScrubLogText(title, p.Secrets()...)
	if p.RichStyle() {
		p.cardActive = true
		p.cardTitle = safeTitle
		p.cardLines = p.cardLines[:0]
	} else {
		prefix := "\n"
		if p.consumeJustCleared() {
			prefix = ""
		}
		fmt.Fprintf(p.Out, "%s--- %s ---\n", prefix, safeTitle)
	}
	p.Logger.logPreScrubbed("card", safeTitle)
}

func (p *Printer) appendCardLine(text string, hangIndent int, blank bool) {
	if p.cardActive {
		p.cardLines = append(p.cardLines, cardBufLine{text: text, hangIndent: hangIndent, blank: blank})
		return
	}
	if blank {
		fmt.Fprintf(p.Out, "%s\n", ansiCyan+"│"+ansiReset)
		return
	}
	fmt.Fprintf(p.Out, "%s%s\n", p.cardBar(), text)
}

func (p *Printer) CardDivider() {
	if p.RichStyle() {
		if p.cardActive {
			p.cardLines = append(p.cardLines, cardBufLine{divider: true})
			return
		}
		fmt.Fprintf(p.Out, "%s%s%s\n", ansiCyan+"├"+ansiReset, ansiDim+strings.Repeat("─", defaultCardRuleWidth)+ansiReset, ansiCyan+"┤"+ansiReset)
		return
	}
	fmt.Fprintln(p.Out)
}

func (p *Printer) CardLine(msg string) {
	safe := redact.ScrubLogText(msg, p.Secrets()...)
	if safe == "" {
		if p.RichStyle() {
			p.appendCardLine("", 0, true)
		} else {
			fmt.Fprintln(p.Out)
		}
		return
	}
	if p.RichStyle() {
		p.appendCardLine(safe, 0, false)
	} else {
		fmt.Fprintf(p.Out, "  %s\n", safe)
	}
}

func (p *Printer) CardMuted(msg string) {
	safe := redact.ScrubLogText(msg, p.Secrets()...)
	if p.RichStyle() {
		p.appendCardLine(ansiDim+safe+ansiReset, 0, false)
	} else {
		fmt.Fprintf(p.Out, "  %s\n", safe)
	}
}

func (p *Printer) CardRows(rows []CardRow) {
	if len(rows) == 0 {
		return
	}
	secrets := p.Secrets()
	maxLabel := 10
	for _, r := range rows {
		maxLabel = max(maxLabel, displayWidth(r.Label))
	}
	for _, r := range rows {
		safeLabel := redact.ScrubLogText(r.Label, secrets...)
		safeVal := redact.ScrubLogText(r.Value, secrets...)
		safeSub := redact.ScrubLogText(r.Subtext, secrets...)
		paddedLabel := padRightDisplay(safeLabel, maxLabel)
		icon := p.statusIcon(r.Status)

		if p.RichStyle() {
			valStyled := safeVal
			switch r.Status {
			case StatusOK:
				valStyled = ansiBoldWht + safeVal + ansiReset
			case StatusWarn:
				valStyled = ansiYellow + safeVal + ansiReset
			case StatusFail:
				valStyled = ansiRed + safeVal + ansiReset
			case StatusMuted:
				valStyled = ansiDim + safeVal + ansiReset
			}
			line := fmt.Sprintf("%s  %s %s", ansiDim+paddedLabel+ansiReset, icon, valStyled)
			if safeSub != "" {
				line += "  " + ansiDim + safeSub + ansiReset
			}
			hang := maxLabel + 2 + displayWidth(icon) + 1
			p.appendCardLine(line, hang, false)
		} else {
			line := fmt.Sprintf("  %s  %s %s", paddedLabel, icon, safeVal)
			if safeSub != "" {
				line += "  (" + safeSub + ")"
			}
			fmt.Fprintln(p.Out, line)
		}
		p.Logger.logPreScrubbed(string(r.Status), fmt.Sprintf("%s: %s %s", safeLabel, safeVal, safeSub))
	}
}

func (p *Printer) CardEnd() {
	if p.RichStyle() {
		if !p.cardActive {
			return
		}
		spec := boxSpec{
			title:       p.cardTitle,
			titleColor:  ansiBoldCyn,
			borderColor: ansiCyan,
			maxOuter:    p.maxBoxOuterWidth(),
			leadNewline: !p.consumeJustCleared(),
			lines:       p.cardLines,
		}
		p.cardActive = false
		p.cardTitle = ""
		p.cardLines = nil
		renderBox(p.Out, spec)
	} else {
		fmt.Fprintln(p.Out, strings.Repeat("-", 44))
	}
}

func (p *Printer) Menu(title, subtitle string, items []MenuItem) {
	p.CardStart(title)
	if strings.TrimSpace(subtitle) != "" {
		p.CardMuted(subtitle)
		p.CardDivider()
	}
	secrets := p.Secrets()
	maxTitle := 0
	for _, it := range items {
		maxTitle = max(maxTitle, displayWidth(it.Title))
	}
	for _, it := range items {
		if it.DividerBefore {
			p.CardDivider()
		} else if it.SpaceBefore {
			p.CardLine("")
		}

		rawKey := "[" + redact.ScrubLogText(it.Key, secrets...) + "]"
		rawTitle := padRightDisplay(redact.ScrubLogText(it.Title, secrets...), maxTitle)
		keyPart, titlePart := rawKey, rawTitle

		tier := it.Tier
		if tier == MenuTierDefault && strings.TrimSpace(it.Key) == "0" {
			tier = MenuTierMuted
		}
		if p.RichStyle() {
			switch tier {
			case MenuTierPrimary:
				keyPart = ansiBoldGrn + keyPart + ansiReset
				titlePart = ansiBoldGrn + titlePart + ansiReset
			case MenuTierSecondary:
				keyPart = ansiCyan + keyPart + ansiReset
			case MenuTierMuted:
				keyPart = ansiDim + keyPart + ansiReset
				titlePart = ansiDim + titlePart + ansiReset
			default:
				keyPart = ansiBoldCyn + keyPart + ansiReset
				titlePart = ansiBoldWht + titlePart + ansiReset
			}
		}
		var extras []string
		if badge := redact.ScrubLogText(it.Badge, secrets...); badge != "" {
			badgeStatus := it.BadgeStatus
			if tier == MenuTierMuted {
				badgeStatus = StatusMuted
			}
			extras = append(extras, p.badgeText(badge, badgeStatus))
		}
		if desc := redact.ScrubLogText(it.Desc, secrets...); desc != "" {
			if p.RichStyle() {
				desc = ansiDim + desc + ansiReset
			}
			extras = append(extras, desc)
		}
		line := keyPart + " " + titlePart
		if len(extras) > 0 {
			line += "  " + strings.Join(extras, "  ")
		}
		if p.RichStyle() {
			hang := displayWidth(rawKey) + 1 + maxTitle + 2
			p.appendCardLine(line, hang, false)
		} else {
			fmt.Fprintf(p.Out, "  %s\n", line)
		}
	}
	p.CardEnd()
}

func (p *Printer) Muted(msg string) {
	redacted := p.trimJustClearedLeadingNewline(redact.ScrubLogText(msg, p.Secrets()...))
	if p.RichStyle() {
		fmt.Fprintf(p.Out, "  %s\n", ansiDim+redacted+ansiReset)
	} else {
		fmt.Fprintf(p.Out, "  %s\n", redacted)
	}
	p.Logger.logPreScrubbed("info", redacted)
}

func renderBox(w io.Writer, spec boxSpec) {
	if w == nil {
		return
	}
	maxOuter := max(spec.maxOuter, minBoxOuterWidth)
	maxInner := maxOuter - 6

	type outRow struct {
		text    string
		width   int
		blank   bool
		divider bool
	}
	var rows []outRow
	contentW := 0
	for _, ln := range spec.lines {
		if ln.divider {
			rows = append(rows, outRow{divider: true})
			continue
		}
		if ln.blank {
			rows = append(rows, outRow{blank: true})
			continue
		}
		for _, wrapped := range wrapANSILine(ln.text, maxInner, ln.hangIndent) {
			if wrapped == "" {
				rows = append(rows, outRow{blank: true})
				continue
			}
			lw := displayWidth(wrapped)
			contentW = max(contentW, lw)
			rows = append(rows, outRow{text: wrapped, width: lw})
		}
	}

	W := min(max(contentW, minBoxInnerWidth), maxInner)
	title := strings.ReplaceAll(strings.ReplaceAll(spec.title, "\r", ""), "\n", " ")
	title = strings.ReplaceAll(title, "\t", "  ")
	tw := displayWidth(title)
	if title != "" {
		if tw+6 > maxOuter {
			title = truncateDisplay(title, max(maxOuter-9, 1)) + "..."
			tw = displayWidth(title)
		}
		W = min(max(W, tw+3), maxInner)
		if W < tw {
			W = tw
		}
	}

	bc := spec.borderColor
	if bc == "" {
		bc = ansiCyan
	}
	tc := spec.titleColor
	if tc == "" {
		tc = ansiBoldCyn
	}

	if spec.leadNewline {
		_, _ = io.WriteString(w, "\n")
	}
	if title != "" {
		ruleLen := max(W-tw+1, 1)
		fmt.Fprintf(w, "%s %s %s\n", bc+"╭─"+ansiReset, tc+title+ansiReset, bc+strings.Repeat("─", ruleLen)+"╮"+ansiReset)
	} else {
		fmt.Fprintf(w, "%s\n", bc+"╭"+strings.Repeat("─", W+4)+"╮"+ansiReset)
	}
	leftBar := bc + "│" + ansiReset
	for _, r := range rows {
		if r.divider {
			fmt.Fprintf(w, "%s%s%s\n", bc+"├"+ansiReset, ansiDim+strings.Repeat("─", W+4)+ansiReset, bc+"┤"+ansiReset)
			continue
		}
		if r.blank {
			fmt.Fprintf(w, "%s%s%s\n", leftBar, strings.Repeat(" ", W+4), leftBar)
			continue
		}
		pad := max(W-r.width, 0)
		fmt.Fprintf(w, "%s  %s%s  %s\n", leftBar, r.text, strings.Repeat(" ", pad), leftBar)
	}
	fmt.Fprintf(w, "%s\n", bc+"╰"+strings.Repeat("─", W+4)+"╯"+ansiReset)
}

func skipANSICSI(s string, i int) (end int, ok bool) {
	if i+1 >= len(s) || s[i] != '\x1b' || s[i+1] != '[' {
		return i, false
	}
	j := i + 2
	for j < len(s) && s[j] >= 0x30 && s[j] <= 0x3F {
		j++
	}
	for j < len(s) && s[j] >= 0x20 && s[j] <= 0x2F {
		j++
	}
	if j < len(s) && s[j] >= 0x40 && s[j] <= 0x7E {
		return j + 1, true
	}
	return i + 1, true
}

func wrapANSILine(raw string, maxWidth, hangIndent int) []string {
	if maxWidth < 2 {
		maxWidth = 2
	}
	if hangIndent < 0 {
		hangIndent = 0
	}
	if hangIndent > 0 && maxWidth-hangIndent < 12 {
		hangIndent = 2
	}
	if maxWidth-hangIndent < 2 {
		hangIndent = 0
	}

	clean := strings.ReplaceAll(strings.ReplaceAll(raw, "\r", ""), "\t", "  ")
	logical := strings.Split(clean, "\n")
	out := make([]string, 0, len(logical))

	for _, seg := range logical {
		if seg == "" {
			out = append(out, "")
			continue
		}
		var cur strings.Builder
		curW := 0
		activeSGR := ""
		for i := 0; i < len(seg); {
			if seg[i] == '\x1b' {
				if end, ok := skipANSICSI(seg, i); ok {
					seq := seg[i:end]
					cur.WriteString(seq)
					if end > i+2 && seg[end-1] == 'm' {
						if seq == ansiReset || seq == "\x1b[m" {
							activeSGR = ""
						} else {
							activeSGR += seq
						}
					}
					i = end
					continue
				}
			}
			r, size := decodeRuneAt(seg, i)
			rw := runeDisplayWidth(r)
			if curW > 0 && curW+rw > maxWidth {
				if activeSGR != "" {
					cur.WriteString(ansiReset)
				}
				out = append(out, cur.String())
				cur.Reset()
				if hangIndent > 0 {
					cur.WriteString(strings.Repeat(" ", hangIndent))
					curW = hangIndent
				} else {
					curW = 0
				}
				if activeSGR != "" {
					cur.WriteString(activeSGR)
				}
			}
			cur.WriteString(seg[i : i+size])
			curW += rw
			i += size
		}
		if activeSGR != "" {
			cur.WriteString(ansiReset)
		}
		out = append(out, cur.String())
	}
	return out
}

func decodeRuneAt(s string, i int) (rune, int) {
	r, size := utf8.DecodeRuneInString(s[i:])
	if size <= 0 {
		return r, 1
	}
	return r, size
}

func truncateDisplay(s string, maxWidth int) string {
	if maxWidth <= 0 {
		return ""
	}
	var b strings.Builder
	w := 0
	for i := 0; i < len(s); {
		if s[i] == '\x1b' {
			if end, ok := skipANSICSI(s, i); ok {
				b.WriteString(s[i:end])
				i = end
				continue
			}
		}
		r, size := decodeRuneAt(s, i)
		rw := runeDisplayWidth(r)
		if w+rw > maxWidth {
			break
		}
		b.WriteString(s[i : i+size])
		w += rw
		i += size
	}
	return b.String()
}

func runeDisplayWidth(r rune) int {
	if r == 0 || r == '\r' || unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || unicode.Is(unicode.Cf, r) {
		return 0
	}
	switch {
	case (r >= 0x1100 && r <= 0x115F) || (r >= 0x2E80 && r <= 0x303E) ||
		(r >= 0x3041 && r <= 0x33FF) || (r >= 0x3400 && r <= 0x4DBF) ||
		(r >= 0x4E00 && r <= 0x9FFF) || (r >= 0xA000 && r <= 0xA4CF) ||
		(r >= 0xAC00 && r <= 0xD7A3) || (r >= 0xF900 && r <= 0xFAFF) ||
		(r >= 0xFE10 && r <= 0xFE19) || (r >= 0xFE30 && r <= 0xFE6F) ||
		(r >= 0xFF01 && r <= 0xFF60) || (r >= 0xFFE0 && r <= 0xFFE6) ||
		(r >= 0x1F1E6 && r <= 0x1F1FF) || (r >= 0x1F300 && r <= 0x1FAFF) ||
		(r >= 0x20000 && r <= 0x2FFFD) || (r >= 0x30000 && r <= 0x3FFFD):
		return 2
	default:
		return 1
	}
}

func displayWidth(s string) int {
	w := 0
	for i := 0; i < len(s); {
		if s[i] == '\x1b' {
			if end, ok := skipANSICSI(s, i); ok {
				i = end
				continue
			}
		}
		r, size := decodeRuneAt(s, i)
		w += runeDisplayWidth(r)
		i += size
	}
	return w
}

func padRightDisplay(s string, targetWidth int) string {
	if w := displayWidth(s); w < targetWidth {
		return s + strings.Repeat(" ", targetWidth-w)
	}
	return s
}
