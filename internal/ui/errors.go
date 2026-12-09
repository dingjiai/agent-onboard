package ui

import (
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	ExitOK         = 0
	ExitGeneral    = 1
	ExitEnvBlocked = 60

	maxRenderDetailRunes = 400
)

// FallbackWebURL is intentionally empty in v1 to keep agent-onboard strictly
// independent and open source. Future builds may wire an optional fallback URL.
var FallbackWebURL = ""

// UserError represents a structured, human-friendly Chinese error with clear
// diagnosis and actionable remediation steps.
type UserError struct {
	Title       string
	Cause       string
	Fix         []string
	DocURL      string
	FallbackURL string
	ExitCode    int
	Err         error
}

// Detail returns a redacted, compact trimmed string of the underlying error,
// or an empty string when Err is nil or blank.
func (e *UserError) Detail() string {
	if e == nil || e.Err == nil {
		return ""
	}
	return compactErrorDetail(e.Err.Error(), 0)
}

func (e *UserError) Error() string {
	if e == nil {
		return ""
	}
	title := ScrubLogText(e.Title)
	cause := ScrubLogText(e.Cause)
	detail := e.Detail()

	base := title
	if cause != "" {
		base = fmt.Sprintf("%s：%s", title, cause)
	}
	if detail != "" && !strings.Contains(cause, detail) && !strings.Contains(title, detail) {
		return fmt.Sprintf("%s（详情：%s）", base, detail)
	}
	return base
}

func (e *UserError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// ErrorExitCode extracts the process exit code from err.
func ErrorExitCode(err error) int {
	if err == nil {
		return ExitOK
	}
	var ue *UserError
	if errors.As(err, &ue) && ue.ExitCode != 0 {
		return ue.ExitCode
	}
	return ExitGeneral
}

// RenderError formats err into a human-friendly Chinese block while redacting
// any secrets from the rendered output.
func RenderError(w io.Writer, err error, secrets ...string) {
	if err == nil || w == nil {
		return
	}
	rich := isWriterTTY(w) && !isNoColorEnv()
	var ue *UserError
	if !errors.As(err, &ue) {
		msg := ScrubLogText(err.Error(), secrets...)
		if rich {
			fmt.Fprintf(w, "\n%s %s\n", ansiBoldRed+"✗ 错误"+ansiReset, msg)
		} else {
			fmt.Fprintf(w, "\n[错误] %s\n", msg)
		}
		return
	}

	title := ScrubLogText(ue.Title, secrets...)
	cause := ScrubLogText(ue.Cause, secrets...)
	if rich {
		fmt.Fprintf(w, "\n%s %s\n", ansiRed+"╭─ ✗"+ansiReset, ansiBoldRed+title+ansiReset)
		if cause != "" {
			fmt.Fprintf(w, "%s  %s%s\n", ansiRed+"│"+ansiReset, ansiDim+"原因："+ansiReset, cause)
		}
		if ue.Err != nil {
			detail := compactErrorDetail(ue.Err.Error(), maxRenderDetailRunes, secrets...)
			if detail != "" && !strings.Contains(cause, detail) {
				fmt.Fprintf(w, "%s  %s%s\n", ansiRed+"│"+ansiReset, ansiDim+"详情：", detail+ansiReset)
			}
		}
		if len(ue.Fix) > 0 {
			fmt.Fprintf(w, "%s  %s\n", ansiRed+"│"+ansiReset, ansiBold+"建议处理："+ansiReset)
			for i, step := range ue.Fix {
				fmt.Fprintf(w, "%s    %d. %s\n", ansiRed+"│"+ansiReset, i+1, ScrubLogText(step, secrets...))
			}
		}
		if docURL := strings.TrimSpace(ue.DocURL); docURL != "" {
			fmt.Fprintf(w, "%s  %s%s\n", ansiRed+"│"+ansiReset, ansiDim+"参考文档："+ansiReset, ScrubLogText(docURL, secrets...))
		}
		fallback := strings.TrimSpace(ue.FallbackURL)
		if fallback == "" {
			fallback = strings.TrimSpace(FallbackWebURL)
		}
		if fallback != "" {
			fmt.Fprintf(w, "%s  %s%s\n", ansiRed+"│"+ansiReset, ansiDim+"备用入口："+ansiReset, ScrubLogText(fallback, secrets...))
		}
		fmt.Fprintf(w, "%s\n", ansiRed+"╰"+strings.Repeat("─", defaultCardRuleWidth)+ansiReset)
		return
	}

	fmt.Fprintf(w, "\n[失败] %s\n", title)
	if cause != "" {
		fmt.Fprintf(w, "  原因：%s\n", cause)
	}
	if ue.Err != nil {
		detail := compactErrorDetail(ue.Err.Error(), maxRenderDetailRunes, secrets...)
		if detail != "" && !strings.Contains(cause, detail) {
			fmt.Fprintf(w, "  详情：%s\n", detail)
		}
	}
	if len(ue.Fix) > 0 {
		fmt.Fprintln(w, "  建议处理：")
		for i, step := range ue.Fix {
			fmt.Fprintf(w, "    %d. %s\n", i+1, ScrubLogText(step, secrets...))
		}
	}
	if docURL := strings.TrimSpace(ue.DocURL); docURL != "" {
		fmt.Fprintf(w, "  参考文档：%s\n", ScrubLogText(docURL, secrets...))
	}
	fallback := strings.TrimSpace(ue.FallbackURL)
	if fallback == "" {
		fallback = strings.TrimSpace(FallbackWebURL)
	}
	if fallback != "" {
		fmt.Fprintf(w, "  备用入口：%s\n", ScrubLogText(fallback, secrets...))
	}
}

func compactErrorDetail(raw string, maxRunes int, secrets ...string) string {
	scrubbed := ScrubLogText(raw, secrets...)
	normalized := strings.ReplaceAll(scrubbed, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")

	var parts []string
	for _, line := range strings.Split(normalized, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			parts = append(parts, t)
		}
	}
	out := strings.Join(parts, " | ")
	if maxRunes > 0 {
		out = truncateRunes(out, maxRunes)
	}
	return out
}

func truncateRunes(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	if max <= 3 {
		return string(runes[:max])
	}
	return string(runes[:max-3]) + "..."
}
