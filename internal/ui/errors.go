package ui

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/redact"
)

const (
	ExitOK               = 0
	ExitGeneral          = 1
	ExitEnvBlocked       = 60
	maxRenderDetailRunes = 400
)

// UserError represents a structured, human-friendly Chinese error.
type UserError struct {
	Code        string
	Title       string
	Cause       string
	Fix         []string
	DocURL      string
	FallbackURL string
	ExitCode    int
	Err         error
}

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
	title := redact.ScrubLogText(e.Title)
	cause := redact.ScrubLogText(e.Cause)
	detail := e.Detail()
	base := title
	if cause != "" {
		base = i18n.Tf("%s：%s", "%s: %s", title, cause)
	}
	if detail != "" && !strings.Contains(cause, detail) && !strings.Contains(title, detail) {
		return i18n.Tf("%s（详情：%s）", "%s (detail: %s)", base, detail)
	}
	return base
}

func (e *UserError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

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

// RenderError formats err into a human-friendly Chinese block while redacting secrets.
func RenderError(w io.Writer, err error, secrets ...string) {
	if err == nil || w == nil {
		return
	}
	rich := isWriterTTY(w) && !isNoColorEnv()
	var ue *UserError
	if !errors.As(err, &ue) {
		msg := redact.ScrubLogText(err.Error(), secrets...)
		if rich {
			fmt.Fprintf(w, "\n%s %s\n", ansiBoldRed+"✗ "+i18n.T("错误", "Error")+ansiReset, msg)
		} else {
			fmt.Fprintf(w, "\n%s %s\n", i18n.T("[错误]", "[Error]"), msg)
		}
		return
	}

	title := redact.ScrubLogText(ue.Title, secrets...)
	cause := redact.ScrubLogText(ue.Cause, secrets...)
	bar, dim, reset := "  ", "", ""
	if rich {
		bar, dim, reset = ansiRed+"│"+ansiReset+"  ", ansiDim, ansiReset
		fmt.Fprintf(w, "\n%s %s\n", ansiRed+"╭─ ✗"+ansiReset, ansiBoldRed+title+ansiReset)
	} else {
		fmt.Fprintf(w, "\n%s %s\n", i18n.T("[失败]", "[Failed]"), title)
	}
	if cause != "" {
		fmt.Fprintf(w, "%s%s%s%s%s\n", bar, dim, i18n.T("原因：", "Cause: "), reset, cause)
	}
	if ue.Err != nil {
		if detail := compactErrorDetail(ue.Err.Error(), maxRenderDetailRunes, secrets...); detail != "" && !strings.Contains(cause, detail) {
			fmt.Fprintf(w, "%s%s%s%s%s\n", bar, dim, i18n.T("详情：", "Detail: "), detail, reset)
		}
	}
	if len(ue.Fix) > 0 {
		if rich {
			fmt.Fprintf(w, "%s%s\n", bar, ansiBold+i18n.T("建议处理：", "Suggested Fix:")+ansiReset)
		} else {
			fmt.Fprintf(w, "%s%s\n", bar, i18n.T("建议处理：", "Suggested Fix:"))
		}
		for i, step := range ue.Fix {
			fmt.Fprintf(w, "%s  %d. %s\n", bar, i+1, redact.ScrubLogText(step, secrets...))
		}
	}
	if docURL := strings.TrimSpace(ue.DocURL); docURL != "" {
		fmt.Fprintf(w, "%s%s%s%s%s\n", bar, dim, i18n.T("参考文档：", "Docs: "), reset, redact.ScrubLogText(docURL, secrets...))
	}
	if fallback := strings.TrimSpace(ue.FallbackURL); fallback != "" {
		fmt.Fprintf(w, "%s%s%s%s%s\n", bar, dim, i18n.T("备用入口：", "Fallback: "), reset, redact.ScrubLogText(fallback, secrets...))
	}
	if rich {
		fmt.Fprintf(w, "%s\n", ansiRed+"╰"+strings.Repeat("─", defaultCardRuleWidth)+ansiReset)
	}
}

func compactErrorDetail(raw string, maxRunes int, secrets ...string) string {
	normalized := strings.ReplaceAll(strings.ReplaceAll(redact.ScrubLogText(raw, secrets...), "\r\n", "\n"), "\r", "\n")
	var parts []string
	for _, line := range strings.Split(normalized, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			parts = append(parts, t)
		}
	}
	out := strings.Join(parts, " | ")
	if maxRunes > 0 {
		runes := []rune(out)
		if len(runes) > maxRunes {
			if maxRunes <= 3 {
				return string(runes[:maxRunes])
			}
			return string(runes[:maxRunes-3]) + "..."
		}
	}
	return out
}
