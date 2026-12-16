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

	clearScreenSeq = "\x1b[3J\x1b[2J\x1b[H"
)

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
	Key         string
	Title       string
	Desc        string
	Badge       string
	BadgeStatus StatusKind
	Tier        MenuTier
	SpaceBefore bool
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

func (p *Printer) CardStart(title string) {
	safeTitle := redact.ScrubLogText(title, p.Secrets()...)
	prefix := "\n"
	if p.consumeJustCleared() {
		prefix = ""
	}
	if p.RichStyle() {
		fmt.Fprintf(p.Out, "%s  %s\n", prefix, ansiBoldCyn+safeTitle+ansiReset)
	} else {
		fmt.Fprintf(p.Out, "%s  %s\n", prefix, safeTitle)
	}
	p.Logger.logPreScrubbed("card", safeTitle)
}

func (p *Printer) CardLine(msg string) {
	safe := redact.ScrubLogText(msg, p.Secrets()...)
	if safe == "" {
		fmt.Fprintln(p.Out)
		return
	}
	fmt.Fprintf(p.Out, "  %s\n", safe)
}

func (p *Printer) CardMuted(msg string) {
	safe := redact.ScrubLogText(msg, p.Secrets()...)
	if p.RichStyle() {
		fmt.Fprintf(p.Out, "  %s\n", ansiDim+safe+ansiReset)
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
			line := fmt.Sprintf("  %s  %s %s", ansiDim+paddedLabel+ansiReset, icon, valStyled)
			if safeSub != "" {
				line += "  " + ansiDim + safeSub + ansiReset
			}
			fmt.Fprintln(p.Out, line)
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

func (p *Printer) CardEnd() {}

func (p *Printer) Menu(title, subtitle string, items []MenuItem) {
	p.menuWithHeader(title, subtitle, "  ", nil, items)
}

func (p *Printer) MenuWithOverview(title, subtitle string, overview []string, items []MenuItem) {
	p.menuWithHeader(title, subtitle, " ", overview, items)
}

func (p *Printer) menuWithHeader(title, subtitle, sep string, overview []string, items []MenuItem) {
	secrets := p.Secrets()
	safeTitle := redact.ScrubLogText(title, secrets...)
	safeSub := redact.ScrubLogText(strings.TrimSpace(subtitle), secrets...)
	prefix := "\n"
	if p.consumeJustCleared() {
		prefix = ""
	}
	if p.RichStyle() {
		if safeSub != "" {
			fmt.Fprintf(p.Out, "%s  %s%s%s\n", prefix, ansiBoldCyn+safeTitle+ansiReset, sep, ansiDim+safeSub+ansiReset)
		} else {
			fmt.Fprintf(p.Out, "%s  %s\n", prefix, ansiBoldCyn+safeTitle+ansiReset)
		}
	} else {
		if safeSub != "" {
			fmt.Fprintf(p.Out, "%s  %s%s%s\n", prefix, safeTitle, sep, safeSub)
		} else {
			fmt.Fprintf(p.Out, "%s  %s\n", prefix, safeTitle)
		}
	}
	for _, line := range overview {
		safeLine := redact.ScrubLogText(line, secrets...)
		fmt.Fprintf(p.Out, "  %s\n", safeLine)
	}
	fmt.Fprintln(p.Out)
	p.Logger.logPreScrubbed("card", safeTitle)
	p.MenuItems(items)
}

func (p *Printer) MenuItems(items []MenuItem) {
	secrets := p.Secrets()
	maxTitle := 0
	for _, it := range items {
		maxTitle = max(maxTitle, displayWidth(it.Title))
	}
	for _, it := range items {
		if it.SpaceBefore {
			fmt.Fprintln(p.Out)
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
			line += "   " + strings.Join(extras, "  ")
		}
		fmt.Fprintf(p.Out, "  %s\n", line)
	}
}

func (p *Printer) GreenCheck() string {
	if p.RichStyle() {
		return ansiBoldGrn + "✓" + ansiReset
	}
	return "✓"
}

func (p *Printer) CheckTag(label string) string {
	safe := redact.ScrubLogText(label, p.Secrets()...)
	if p.RichStyle() {
		return ansiGreen + "✓ " + safe + ansiReset
	}
	return "✓ " + safe
}

func (p *Printer) BoldText(s string) string {
	safe := redact.ScrubLogText(s, p.Secrets()...)
	if p.RichStyle() {
		return ansiBoldWht + safe + ansiReset
	}
	return safe
}

func (p *Printer) DimText(s string) string {
	safe := redact.ScrubLogText(s, p.Secrets()...)
	if p.RichStyle() {
		return ansiDim + safe + ansiReset
	}
	return safe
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

func decodeRuneAt(s string, i int) (rune, int) {
	r, size := utf8.DecodeRuneInString(s[i:])
	if size <= 0 {
		return r, 1
	}
	return r, size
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

func DisplayWidth(s string) int { return displayWidth(s) }

func PadRightDisplay(s string, targetWidth int) string { return padRightDisplay(s, targetWidth) }

func padRightDisplay(s string, targetWidth int) string {
	if w := displayWidth(s); w < targetWidth {
		return s + strings.Repeat(" ", targetWidth-w)
	}
	return s
}
