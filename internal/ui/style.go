package ui

import (
	"fmt"
	"io"
	"os"
	"strings"
	"unicode"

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
)

// StatusKind represents a semantic status badge for structured CLI cards and rows.
type StatusKind string

const (
	StatusOK    StatusKind = "ok"
	StatusWarn  StatusKind = "warn"
	StatusFail  StatusKind = "fail"
	StatusInfo  StatusKind = "info"
	StatusMuted StatusKind = "muted"
)

// CardRow represents a single aligned key-value status item inside a rounded CLI card.
type CardRow struct {
	Label   string
	Value   string
	Status  StatusKind
	Subtext string
}

// MenuItem represents a selectable option inside a modular CLI menu card.
type MenuItem struct {
	Key         string
	Title       string
	Desc        string
	Badge       string
	BadgeStatus StatusKind
}

func isNoColorEnv() bool {
	if _, ok := os.LookupEnv("NO_COLOR"); ok {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("TERM")), "dumb") {
		return true
	}
	return false
}

func isWriterTTY(w io.Writer) bool {
	if w == nil {
		return false
	}
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	return term.IsTerminal(int(f.Fd()))
}

// RichStyle reports whether this Printer should emit ANSI colors and Unicode
// left-accent rounded cards instead of plain ASCII fallback text.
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

func (p *Printer) colorize(code, text string) string {
	if !p.RichStyle() || text == "" {
		return text
	}
	return code + text + ansiReset
}

func (p *Printer) statusIcon(kind StatusKind) string {
	if !p.RichStyle() {
		switch kind {
		case StatusOK:
			return "[通过]"
		case StatusWarn:
			return "[提示]"
		case StatusFail:
			return "[不通过]"
		case StatusMuted:
			return "[未配置]"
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
	switch kind {
	case StatusOK:
		return ansiGreen + "[" + badge + "]" + ansiReset
	case StatusWarn:
		return ansiYellow + "[" + badge + "]" + ansiReset
	case StatusFail:
		return ansiRed + "[" + badge + "]" + ansiReset
	case StatusMuted:
		return ansiDim + "[" + badge + "]" + ansiReset
	default:
		return ansiCyan + "[" + badge + "]" + ansiReset
	}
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
	used := displayWidth(title)
	rem := totalWidth - used - 4
	if rem < 6 {
		rem = 6
	}
	return strings.Repeat("─", rem)
}

// CardStart opens a left-accent rounded card section (╭─ title ────).
// Because there is no right-hand closing border, CJK and icon glyphs never misalign
// on any Windows PowerShell / conhost / Windows Terminal font.
func (p *Printer) CardStart(title string) {
	safeTitle := ScrubLogText(title, p.Secrets()...)
	if p.RichStyle() {
		fill := p.ruleFill(safeTitle, defaultCardRuleWidth)
		fmt.Fprintf(p.Out, "\n%s %s %s\n",
			ansiCyan+"╭─"+ansiReset,
			ansiBoldCyn+safeTitle+ansiReset,
			ansiCyan+fill+ansiReset,
		)
	} else {
		fmt.Fprintf(p.Out, "\n--- %s ---\n", safeTitle)
	}
	p.Logger.logPreScrubbed("card", safeTitle)
}

// CardLine writes a single scrubbed text line inside an open card section.
func (p *Printer) CardLine(msg string) {
	safe := ScrubLogText(msg, p.Secrets()...)
	if safe == "" {
		if p.RichStyle() {
			fmt.Fprintf(p.Out, "%s\n", ansiCyan+"│"+ansiReset)
		} else {
			fmt.Fprintln(p.Out)
		}
		return
	}
	fmt.Fprintf(p.Out, "%s%s\n", p.cardBar(), safe)
}

// CardMuted writes a dimmed secondary note inside an open card section.
func (p *Printer) CardMuted(msg string) {
	safe := ScrubLogText(msg, p.Secrets()...)
	if p.RichStyle() {
		fmt.Fprintf(p.Out, "%s%s\n", p.cardBar(), ansiDim+safe+ansiReset)
	} else {
		fmt.Fprintf(p.Out, "  %s\n", safe)
	}
}

// CardRows renders aligned key-value status rows inside an open card section.
func (p *Printer) CardRows(rows []CardRow) {
	if len(rows) == 0 {
		return
	}
	secrets := p.Secrets()
	maxLabel := 0
	for _, r := range rows {
		w := displayWidth(r.Label)
		if w > maxLabel {
			maxLabel = w
		}
	}
	if maxLabel < 10 {
		maxLabel = 10
	}
	for _, r := range rows {
		safeLabel := ScrubLogText(r.Label, secrets...)
		safeVal := ScrubLogText(r.Value, secrets...)
		safeSub := ScrubLogText(r.Subtext, secrets...)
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
			line := fmt.Sprintf("%s%s  %s %s", p.cardBar(), ansiDim+paddedLabel+ansiReset, icon, valStyled)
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

// CardEnd closes an open left-accent rounded card section (╰────────).
func (p *Printer) CardEnd() {
	if p.RichStyle() {
		fmt.Fprintf(p.Out, "%s\n", ansiCyan+"╰"+strings.Repeat("─", defaultCardRuleWidth)+ansiReset)
	} else {
		fmt.Fprintln(p.Out, strings.Repeat("-", 44))
	}
}

// Menu renders a clean modular menu inside a left-accent rounded card.
func (p *Printer) Menu(title, subtitle string, items []MenuItem) {
	p.CardStart(title)
	if strings.TrimSpace(subtitle) != "" {
		p.CardMuted(subtitle)
		p.CardLine("")
	}
	secrets := p.Secrets()
	maxTitle := 0
	for _, it := range items {
		if w := displayWidth(it.Title); w > maxTitle {
			maxTitle = w
		}
	}
	for _, it := range items {
		safeKey := ScrubLogText(it.Key, secrets...)
		safeTitle := ScrubLogText(it.Title, secrets...)
		safeDesc := ScrubLogText(it.Desc, secrets...)
		safeBadge := ScrubLogText(it.Badge, secrets...)

		keyPart := "[" + safeKey + "]"
		if p.RichStyle() {
			keyPart = ansiBoldCyn + keyPart + ansiReset
		}
		titlePart := padRightDisplay(safeTitle, maxTitle)
		if p.RichStyle() {
			titlePart = ansiBoldWht + titlePart + ansiReset
		}

		var extras []string
		if safeBadge != "" {
			extras = append(extras, p.badgeText(safeBadge, it.BadgeStatus))
		}
		if safeDesc != "" {
			if p.RichStyle() {
				extras = append(extras, ansiDim+safeDesc+ansiReset)
			} else {
				extras = append(extras, safeDesc)
			}
		}

		if len(extras) > 0 {
			fmt.Fprintf(p.Out, "%s%s %s  %s\n", p.cardBar(), keyPart, titlePart, strings.Join(extras, "  "))
		} else {
			fmt.Fprintf(p.Out, "%s%s %s\n", p.cardBar(), keyPart, titlePart)
		}
	}
	p.CardEnd()
}

// Muted prints a dimmed secondary hint line outside a card.
func (p *Printer) Muted(msg string) {
	redacted := ScrubLogText(msg, p.Secrets()...)
	if p.RichStyle() {
		fmt.Fprintf(p.Out, "  %s\n", ansiDim+redacted+ansiReset)
	} else {
		fmt.Fprintf(p.Out, "  %s\n", redacted)
	}
	p.Logger.logPreScrubbed("info", redacted)
}

// Divider prints a subtle horizontal rule with an optional label.
func (p *Printer) Divider(label string) {
	safe := ScrubLogText(strings.TrimSpace(label), p.Secrets()...)
	if p.RichStyle() {
		if safe == "" {
			fmt.Fprintf(p.Out, "  %s\n", ansiDim+strings.Repeat("─", 52)+ansiReset)
			return
		}
		fill := p.ruleFill(safe, 52)
		fmt.Fprintf(p.Out, "\n  %s %s %s\n", ansiDim+"──"+ansiReset, ansiBold+safe+ansiReset, ansiDim+fill+ansiReset)
		return
	}
	if safe == "" {
		fmt.Fprintln(p.Out, "  --------------------------------------------------")
		return
	}
	fmt.Fprintf(p.Out, "\n  -- %s --\n", safe)
}

// displayWidth estimates terminal cell width for ASCII + CJK/fullwidth runes.
func displayWidth(s string) int {
	w := 0
	for _, r := range s {
		w += runeDisplayWidth(r)
	}
	return w
}

func runeDisplayWidth(r rune) int {
	if r == 0 || unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || unicode.Is(unicode.Cf, r) {
		return 0
	}
	// East Asian Wide / Fullwidth ranges covering CJK Unified Ideographs, punctuation,
	// fullwidth ASCII, and common Chinese UI glyphs.
	switch {
	case r >= 0x1100 && r <= 0x115F,
		r >= 0x2E80 && r <= 0x303E,
		r >= 0x3041 && r <= 0x33FF,
		r >= 0x3400 && r <= 0x4DBF,
		r >= 0x4E00 && r <= 0x9FFF,
		r >= 0xA000 && r <= 0xA4CF,
		r >= 0xAC00 && r <= 0xD7A3,
		r >= 0xF900 && r <= 0xFAFF,
		r >= 0xFE10 && r <= 0xFE19,
		r >= 0xFE30 && r <= 0xFE6F,
		r >= 0xFF01 && r <= 0xFF60,
		r >= 0xFFE0 && r <= 0xFFE6,
		r >= 0x20000 && r <= 0x2FFFD,
		r >= 0x30000 && r <= 0x3FFFD:
		return 2
	default:
		return 1
	}
}

func padRightDisplay(s string, targetWidth int) string {
	w := displayWidth(s)
	if w >= targetWidth {
		return s
	}
	return s + strings.Repeat(" ", targetWidth-w)
}
