package ui

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/dingjiai/agent-onboard/internal/redact"
	"golang.org/x/term"
)

// Printer handles all terminal interaction and structured Chinese output.
type Printer struct {
	In             io.Reader
	Out            io.Writer
	Err            io.Writer
	IsTTYFunc      func() bool
	IsOutTTYFunc   func() bool
	ForceRichStyle *bool
	SkipExitPause  bool
	ReadSecretFn   func(prompt string) (string, error)
	Logger         *DiagLogger

	inputMu   sync.Mutex
	reader    *bufio.Reader
	readerSrc io.Reader

	secretsMu sync.Once
	secrets   *redact.SecretRegistry

	// Optional internal seams for deterministic unit testing of TTY paste/ReadPassword interaction.
	terminalFDFn   func() (int, bool)
	readPasswordFn func(fd int) ([]byte, error)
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
		In:        in,
		Out:       out,
		Err:       errOut,
		reader:    bufio.NewReader(in),
		readerSrc: in,
		secrets:   redact.NewSecretRegistry(),
	}
	p.IsTTYFunc = func() bool {
		f, ok := p.In.(*os.File)
		if !ok {
			return false
		}
		return term.IsTerminal(int(f.Fd()))
	}
	p.IsOutTTYFunc = func() bool {
		return isWriterTTY(p.Out)
	}
	return p
}

func (p *Printer) secretRegistry() *redact.SecretRegistry {
	p.secretsMu.Do(func() {
		if p.secrets == nil {
			p.secrets = redact.NewSecretRegistry()
		}
	})
	return p.secrets
}

func (p *Printer) ensureReaderLocked() *bufio.Reader {
	in := p.In
	if in == nil {
		in = os.Stdin
		p.In = in
	}
	if p.reader == nil || p.readerSrc != in {
		p.reader = bufio.NewReader(in)
		p.readerSrc = in
	}
	return p.reader
}

func (p *Printer) terminalInputFD() (int, bool) {
	if p.terminalFDFn != nil {
		return p.terminalFDFn()
	}
	in := p.In
	if in == nil {
		return 0, false
	}
	f, ok := in.(*os.File)
	if !ok {
		return 0, false
	}
	fd := int(f.Fd())
	if !term.IsTerminal(fd) {
		return 0, false
	}
	if p.IsTTYFunc != nil && !p.IsTTYFunc() {
		return 0, false
	}
	return fd, true
}

func (p *Printer) callReadPassword(fd int) ([]byte, error) {
	if p.readPasswordFn != nil {
		return p.readPasswordFn(fd)
	}
	return term.ReadPassword(fd)
}

// RegisterSecret ensures the secret is redacted in subsequent output and logs.
func (p *Printer) RegisterSecret(secret string) {
	if p == nil {
		return
	}
	p.secretRegistry().Register(secret)
}

// Secrets returns all registered secrets for redaction.
func (p *Printer) Secrets() []string {
	if p == nil {
		return nil
	}
	return p.secretRegistry().Secrets()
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
	if p == nil || p.IsTTYFunc == nil {
		return false
	}
	return p.IsTTYFunc()
}

func (p *Printer) Printf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	fmt.Fprint(p.Out, ScrubLogText(msg, p.Secrets()...))
}

func (p *Printer) Println(args ...any) {
	msg := fmt.Sprintln(args...)
	fmt.Fprint(p.Out, ScrubLogText(msg, p.Secrets()...))
}

func (p *Printer) Banner(title, subtitle string) {
	secrets := p.Secrets()
	safeTitle := ScrubLogText(title, secrets...)
	safeSubtitle := ScrubLogText(subtitle, secrets...)
	if p.RichStyle() {
		fmt.Fprintf(p.Out, "\n%s\n", ansiCyan+"╭"+strings.Repeat("─", defaultCardRuleWidth)+ansiReset)
		fmt.Fprintf(p.Out, "%s%s\n", p.cardBar(), ansiBoldCyn+safeTitle+ansiReset)
		if subtitle != "" {
			fmt.Fprintf(p.Out, "%s%s\n", p.cardBar(), ansiDim+safeSubtitle+ansiReset)
		}
		fmt.Fprintf(p.Out, "%s\n", ansiCyan+"╰"+strings.Repeat("─", defaultCardRuleWidth)+ansiReset)
	} else {
		fmt.Fprintln(p.Out, "============================================================")
		fmt.Fprintf(p.Out, "  %s\n", safeTitle)
		if subtitle != "" {
			fmt.Fprintf(p.Out, "  %s\n", safeSubtitle)
		}
		fmt.Fprintln(p.Out, "============================================================")
	}
	p.Logger.logPreScrubbed("banner", safeTitle+" | "+safeSubtitle)
}

func (p *Printer) Step(index, total int, title string) {
	safeTitle := ScrubLogText(title, p.Secrets()...)
	if p.RichStyle() {
		header := fmt.Sprintf("[%d/%d] %s", index, total, safeTitle)
		fill := p.ruleFill(header, defaultCardRuleWidth)
		fmt.Fprintf(p.Out, "\n%s %s %s\n",
			ansiCyan+"╭─"+ansiReset,
			ansiBoldCyn+header+ansiReset,
			ansiCyan+fill+ansiReset,
		)
	} else {
		fmt.Fprintf(p.Out, "\n[%d/%d] %s\n", index, total, safeTitle)
	}
	p.Logger.logPreScrubbed("step", fmt.Sprintf("[%d/%d] %s", index, total, safeTitle))
}

func (p *Printer) Info(msg string) {
	redacted := ScrubLogText(msg, p.Secrets()...)
	if p.RichStyle() {
		fmt.Fprintf(p.Out, "  %s %s\n", ansiCyan+"•"+ansiReset, redacted)
	} else {
		fmt.Fprintf(p.Out, "  • %s\n", redacted)
	}
	p.Logger.logPreScrubbed("info", redacted)
}

func (p *Printer) OK(msg string) {
	redacted := ScrubLogText(msg, p.Secrets()...)
	if p.RichStyle() {
		fmt.Fprintf(p.Out, "  %s %s\n", ansiBoldGrn+"✓"+ansiReset, redacted)
	} else {
		fmt.Fprintf(p.Out, "  [通过] %s\n", redacted)
	}
	p.Logger.logPreScrubbed("ok", redacted)
}

func (p *Printer) Warn(msg string) {
	redacted := ScrubLogText(msg, p.Secrets()...)
	if p.RichStyle() {
		fmt.Fprintf(p.Out, "  %s %s\n", ansiBoldYel+"⚠"+ansiReset, redacted)
	} else {
		fmt.Fprintf(p.Out, "  [提示] %s\n", redacted)
	}
	p.Logger.logPreScrubbed("warn", redacted)
}

func (p *Printer) Fail(msg string) {
	redacted := ScrubLogText(msg, p.Secrets()...)
	if p.RichStyle() {
		fmt.Fprintf(p.Out, "  %s %s\n", ansiBoldRed+"✗"+ansiReset, redacted)
	} else {
		fmt.Fprintf(p.Out, "  [不通过] %s\n", redacted)
	}
	p.Logger.logPreScrubbed("fail", redacted)
}

// readLineUnbuffered reads a single '\n'-terminated line 1 byte at a time from r
// so an interactive TTY never pre-reads subsequent pasted lines into a 4 KiB
// userspace buffer ahead of term.ReadPassword (DU-P1-4).
func readLineUnbuffered(r io.Reader) (string, error) {
	var buf []byte
	var one [1]byte
	for {
		n, err := r.Read(one[:])
		if n > 0 {
			b := one[0]
			buf = append(buf, b)
			if b == '\n' {
				return strings.TrimSpace(string(buf)), nil
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				if len(buf) == 0 {
					return "", io.EOF
				}
				return strings.TrimSpace(string(buf)), nil
			}
			return "", err
		}
	}
}

func readLineFromBufio(r *bufio.Reader) (string, error) {
	line, err := r.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	if errors.Is(err, io.EOF) && line == "" {
		return "", io.EOF
	}
	return strings.TrimSpace(line), nil
}

// PromptLine prints a prompt and reads a single trimmed line.
func (p *Printer) PromptLine(prompt string) (string, error) {
	defer TemporarilyRestoreQuickEdit()()
	fmt.Fprint(p.Out, prompt)

	p.inputMu.Lock()
	defer p.inputMu.Unlock()

	r := p.ensureReaderLocked()
	if _, isTerm := p.terminalInputFD(); isTerm && r.Buffered() == 0 {
		return readLineUnbuffered(p.In)
	}
	return readLineFromBufio(r)
}

// PromptSecret reads a secret with terminal echo disabled when stdin is a TTY,
// draining or consuming any bytes already buffered in p.reader so multi-line
// paste before PromptSecret never desynchronizes stdin (DU-P1-4).
func (p *Printer) PromptSecret(prompt string) (string, error) {
	if p.ReadSecretFn != nil {
		return p.ReadSecretFn(prompt)
	}
	defer TemporarilyRestoreQuickEdit()()
	fmt.Fprint(p.Out, prompt)

	p.inputMu.Lock()
	defer p.inputMu.Unlock()

	r := p.ensureReaderLocked()
	if fd, isTerm := p.terminalInputFD(); isTerm {
		if nBuf := r.Buffered(); nBuf > 0 {
			peeked, _ := r.Peek(nBuf)
			if bytes.IndexByte(peeked, '\n') >= 0 {
				line, err := readLineFromBufio(r)
				fmt.Fprintln(p.Out)
				return line, err
			}
			prefix := make([]byte, nBuf)
			_, _ = io.ReadFull(r, prefix)
			b, err := p.callReadPassword(fd)
			fmt.Fprintln(p.Out)
			if err != nil && len(b) == 0 {
				return "", err
			}
			return strings.TrimSpace(string(prefix) + string(b)), nil
		}

		b, err := p.callReadPassword(fd)
		fmt.Fprintln(p.Out)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(b)), nil
	}

	return readLineFromBufio(r)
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
