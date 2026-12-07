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

func (e *UserError) Error() string {
	if e == nil {
		return ""
	}
	if e.Cause != "" {
		return fmt.Sprintf("%s：%s", e.Title, e.Cause)
	}
	return e.Title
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
	var ue *UserError
	if !errors.As(err, &ue) {
		msg := Redact(err.Error(), secrets...)
		fmt.Fprintf(w, "\n[错误] %s\n", msg)
		return
	}

	title := Redact(ue.Title, secrets...)
	cause := Redact(ue.Cause, secrets...)
	fmt.Fprintf(w, "\n[失败] %s\n", title)
	if cause != "" {
		fmt.Fprintf(w, "  原因：%s\n", cause)
	}
	if len(ue.Fix) > 0 {
		fmt.Fprintln(w, "  建议处理：")
		for i, step := range ue.Fix {
			fmt.Fprintf(w, "    %d. %s\n", i+1, Redact(step, secrets...))
		}
	}
	if strings.TrimSpace(ue.DocURL) != "" {
		fmt.Fprintf(w, "  参考文档：%s\n", ue.DocURL)
	}
	fallback := strings.TrimSpace(ue.FallbackURL)
	if fallback == "" {
		fallback = strings.TrimSpace(FallbackWebURL)
	}
	if fallback != "" {
		fmt.Fprintf(w, "  备用入口：%s\n", fallback)
	}
}
