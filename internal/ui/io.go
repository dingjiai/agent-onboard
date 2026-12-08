package ui

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"
)

// Printer handles all terminal interaction and structured Chinese output.
type Printer struct {
	In            io.Reader
	Out           io.Writer
	Err           io.Writer
	IsTTYFunc     func() bool
	ReadSecretFn  func(prompt string) (string, error)
	Logger        *DiagLogger
	reader        *bufio.Reader
	activeSecrets []string
}

// NewPrinter creates a Printer attached to stdio.
func NewPrinter(in io.Reader, out, errOut io.Writer) *Printer {
	if in == nil {
		in = os.Stdin
	}
	if out == nil {
		out = os.Stdout
	}
	if errOut == nil {
		errOut = os.Stderr
	}
	p := &Printer{
		In:     in,
		Out:    out,
		Err:    errOut,
		reader: bufio.NewReader(in),
	}
	p.IsTTYFunc = func() bool {
		f, ok := in.(*os.File)
		if !ok {
			return false
		}
		return term.IsTerminal(int(f.Fd()))
	}
	return p
}

// RegisterSecret ensures the secret is redacted in subsequent error output.
func (p *Printer) RegisterSecret(secret string) {
	s := strings.TrimSpace(secret)
	if s == "" {
		return
	}
	p.activeSecrets = append(p.activeSecrets, s)
}

// Secrets returns all registered secrets for redaction.
func (p *Printer) Secrets() []string {
	return append([]string(nil), p.activeSecrets...)
}

// CloseLogger closes any attached diagnostic log file handle (important on Windows before uninstall deletes logs/).
func (p *Printer) CloseLogger() {
	if p != nil && p.Logger != nil {
		_ = p.Logger.Close()
	}
}

// LogPath returns the path to the attached diagnostic log file, if any.
func (p *Printer) LogPath() string {
	if p == nil || p.Logger == nil {
		return ""
	}
	return p.Logger.Path()
}

// IsTTY reports whether stdin is an interactive terminal.
func (p *Printer) IsTTY() bool {
	if p.IsTTYFunc == nil {
		return false
	}
	return p.IsTTYFunc()
}

func (p *Printer) Printf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	fmt.Fprint(p.Out, ScrubLogText(msg, p.activeSecrets...))
}

func (p *Printer) Println(args ...any) {
	msg := fmt.Sprintln(args...)
	fmt.Fprint(p.Out, ScrubLogText(msg, p.activeSecrets...))
}

func (p *Printer) Banner(title, subtitle string) {
	safeTitle := ScrubLogText(title, p.activeSecrets...)
	safeSubtitle := ScrubLogText(subtitle, p.activeSecrets...)
	fmt.Fprintln(p.Out, "============================================================")
	fmt.Fprintf(p.Out, "  %s\n", safeTitle)
	if subtitle != "" {
		fmt.Fprintf(p.Out, "  %s\n", safeSubtitle)
	}
	fmt.Fprintln(p.Out, "============================================================")
	p.Logger.Log("banner", safeTitle+" | "+safeSubtitle, p.activeSecrets...)
}

func (p *Printer) Step(index, total int, title string) {
	safeTitle := ScrubLogText(title, p.activeSecrets...)
	fmt.Fprintf(p.Out, "\n[%d/%d] %s\n", index, total, safeTitle)
	p.Logger.Log("step", fmt.Sprintf("[%d/%d] %s", index, total, safeTitle), p.activeSecrets...)
}

func (p *Printer) Info(msg string) {
	redacted := ScrubLogText(msg, p.activeSecrets...)
	fmt.Fprintf(p.Out, "  • %s\n", redacted)
	p.Logger.Log("info", redacted, p.activeSecrets...)
}

func (p *Printer) OK(msg string) {
	redacted := ScrubLogText(msg, p.activeSecrets...)
	fmt.Fprintf(p.Out, "  [通过] %s\n", redacted)
	p.Logger.Log("ok", redacted, p.activeSecrets...)
}

func (p *Printer) Warn(msg string) {
	redacted := ScrubLogText(msg, p.activeSecrets...)
	fmt.Fprintf(p.Out, "  [提示] %s\n", redacted)
	p.Logger.Log("warn", redacted, p.activeSecrets...)
}

func (p *Printer) Fail(msg string) {
	redacted := ScrubLogText(msg, p.activeSecrets...)
	fmt.Fprintf(p.Out, "  [不通过] %s\n", redacted)
	p.Logger.Log("fail", redacted, p.activeSecrets...)
}

// PromptLine prints a prompt and reads a single trimmed line.
func (p *Printer) PromptLine(prompt string) (string, error) {
	defer TemporarilyRestoreQuickEdit()()
	fmt.Fprint(p.Out, prompt)
	line, err := p.reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	if errors.Is(err, io.EOF) && line == "" {
		return "", io.EOF
	}
	return strings.TrimSpace(line), nil
}

// PromptSecret reads a secret with terminal echo disabled when stdin is a TTY.
func (p *Printer) PromptSecret(prompt string) (string, error) {
	if p.ReadSecretFn != nil {
		return p.ReadSecretFn(prompt)
	}
	defer TemporarilyRestoreQuickEdit()()
	fmt.Fprint(p.Out, prompt)
	if f, ok := p.In.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		b, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(p.Out)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(b)), nil
	}
	line, err := p.reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	if errors.Is(err, io.EOF) && line == "" {
		return "", io.EOF
	}
	return strings.TrimSpace(line), nil
}

// Confirm prompts the user for explicit yes/no confirmation.
// In non-TTY environments, it refuses to confirm unless defaultYes is forced by caller.
func (p *Printer) Confirm(prompt string) (bool, error) {
	if !p.IsTTY() {
		return false, &UserError{
			Title:    "非交互终端下已拒绝自动写入",
			Cause:    "当前不是可交互终端（例如管道或重定向执行），为防止误改本机配置已主动停止。",
			Fix:      []string{"请在正常终端窗口中直接运行，或确认无误后附加 --yes 参数执行。"},
			ExitCode: ExitGeneral,
		}
	}
	ans, err := p.PromptLine(prompt)
	if err != nil {
		return false, err
	}
	ans = strings.ToLower(strings.TrimSpace(ans))
	return ans == "y" || ans == "yes", nil
}
