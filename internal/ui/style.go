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
	safeTitle := ScrubLogText(title, p.Secrets()...)
	if p.RichStyle() {
		fmt.Fprintf(p.Out, "\n%s %s %s\n", ansiCyan+"╭─"+ansiReset, ansiBoldCyn+safeTitle+ansiReset, ansiCyan+p.ruleFill(safeTitle, defaultCardRuleWidth)+ansiReset)
	} else {
		fmt.Fprintf(p.Out, "\n--- %s ---\n", safeTitle)
	}
	p.Logger.logPreScrubbed("card", safeTitle)
}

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

func (p *Printer) CardMuted(msg string) {
	safe := ScrubLogText(msg, p.Secrets()...)
	if p.RichStyle() {
		fmt.Fprintf(p.Out, "%s%s\n", p.cardBar(), ansiDim+safe+ansiReset)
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

func (p *Printer) CardEnd() {
	if p.RichStyle() {
		fmt.Fprintf(p.Out, "%s\n", ansiCyan+"╰"+strings.Repeat("─", defaultCardRuleWidth)+ansiReset)
	} else {
		fmt.Fprintln(p.Out, strings.Repeat("-", 44))
	}
}

func (p *Printer) Menu(title, subtitle string, items []MenuItem) {
	p.CardStart(title)
	if strings.TrimSpace(subtitle) != "" {
		p.CardMuted(subtitle)
		p.CardLine("")
	}
	secrets := p.Secrets()
	maxTitle := 0
	for _, it := range items {
		maxTitle = max(maxTitle, displayWidth(it.Title))
	}
	for _, it := range items {
		keyPart := "[" + ScrubLogText(it.Key, secrets...) + "]"
		titlePart := padRightDisplay(ScrubLogText(it.Title, secrets...), maxTitle)
		if p.RichStyle() {
			keyPart = ansiBoldCyn + keyPart + ansiReset
			titlePart = ansiBoldWht + titlePart + ansiReset
		}
		var extras []string
		if badge := ScrubLogText(it.Badge, secrets...); badge != "" {
			extras = append(extras, p.badgeText(badge, it.BadgeStatus))
		}
		if desc := ScrubLogText(it.Desc, secrets...); desc != "" {
			if p.RichStyle() {
				desc = ansiDim + desc + ansiReset
			}
			extras = append(extras, desc)
		}
		if len(extras) > 0 {
			fmt.Fprintf(p.Out, "%s%s %s  %s\n", p.cardBar(), keyPart, titlePart, strings.Join(extras, "  "))
		} else {
			fmt.Fprintf(p.Out, "%s%s %s\n", p.cardBar(), keyPart, titlePart)
		}
	}
	p.CardEnd()
}

func (p *Printer) Muted(msg string) {
	redacted := ScrubLogText(msg, p.Secrets()...)
	if p.RichStyle() {
		fmt.Fprintf(p.Out, "  %s\n", ansiDim+redacted+ansiReset)
	} else {
		fmt.Fprintf(p.Out, "  %s\n", redacted)
	}
	p.Logger.logPreScrubbed("info", redacted)
}

func (p *Printer) Divider(label string) {
	safe := ScrubLogText(strings.TrimSpace(label), p.Secrets()...)
	if p.RichStyle() {
		if safe == "" {
			fmt.Fprintf(p.Out, "  %s\n", ansiDim+strings.Repeat("─", 52)+ansiReset)
			return
		}
		fmt.Fprintf(p.Out, "\n  %s %s %s\n", ansiDim+"──"+ansiReset, ansiBold+safe+ansiReset, ansiDim+p.ruleFill(safe, 52)+ansiReset)
		return
	}
	if safe == "" {
		fmt.Fprintln(p.Out, "  --------------------------------------------------")
		return
	}
	fmt.Fprintf(p.Out, "\n  -- %s --\n", safe)
}

func displayWidth(s string) int {
	w := 0
	for _, r := range s {
		if r == 0 || unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		switch {
		case (r >= 0x1100 && r <= 0x115F) || (r >= 0x2E80 && r <= 0x303E) ||
			(r >= 0x3041 && r <= 0x33FF) || (r >= 0x3400 && r <= 0x4DBF) ||
			(r >= 0x4E00 && r <= 0x9FFF) || (r >= 0xA000 && r <= 0xA4CF) ||
			(r >= 0xAC00 && r <= 0xD7A3) || (r >= 0xF900 && r <= 0xFAFF) ||
			(r >= 0xFE10 && r <= 0xFE19) || (r >= 0xFE30 && r <= 0xFE6F) ||
			(r >= 0xFF01 && r <= 0xFF60) || (r >= 0xFFE0 && r <= 0xFFE6) ||
			(r >= 0x20000 && r <= 0x2FFFD) || (r >= 0x30000 && r <= 0x3FFFD):
			w += 2
		default:
			w++
		}
	}
	return w
}

func padRightDisplay(s string, targetWidth int) string {
	if w := displayWidth(s); w < targetWidth {
		return s + strings.Repeat(" ", targetWidth-w)
	}
	return s
}
