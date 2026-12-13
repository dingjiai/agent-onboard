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

	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/redact"
	"golang.org/x/term"
)

// Printer handles all terminal interaction and structured Chinese output.
type Printer struct {
	In               io.Reader
	Out              io.Writer
	Err              io.Writer
	IsTTYFunc        func() bool
	IsOutTTYFunc     func() bool
	ForceRichStyle   *bool
	ForceClearScreen *bool
	TermWidthFunc    func() int
	SkipExitPause    bool
	ReadSecretFn     func(prompt string) (string, error)
	Logger           *DiagLogger

	justCleared bool
	cardActive  bool
	cardTitle   string
	cardLines   []cardBufLine

	inputMu   sync.Mutex
	reader    *bufio.Reader
	readerSrc io.Reader

	secretsMu sync.Once
	secrets   *redact.SecretRegistry

	terminalFDFn   func() (int, bool)
	readPasswordFn func(fd int) ([]byte, error)
}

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
		return ok && term.IsTerminal(int(f.Fd()))
	}
	p.IsOutTTYFunc = func() bool { return isWriterTTY(p.Out) }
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
	if p.In == nil {
		p.In = os.Stdin
	}
	if p.reader == nil || p.readerSrc != p.In {
		p.reader = bufio.NewReader(p.In)
		p.readerSrc = p.In
	}
	return p.reader
}

func (p *Printer) terminalInputFD() (int, bool) {
	if p.terminalFDFn != nil {
		return p.terminalFDFn()
	}
	f, ok := p.In.(*os.File)
	if !ok {
		return 0, false
	}
	fd := int(f.Fd())
	if !term.IsTerminal(fd) || (p.IsTTYFunc != nil && !p.IsTTYFunc()) {
		return 0, false
	}
	return fd, true
}

var (
	activeTermMu      sync.Mutex
	activeTermRestore func()
)

func registerActiveTermRestore(fn func()) func() {
	activeTermMu.Lock()
	activeTermRestore = fn
	activeTermMu.Unlock()
	return func() {
		activeTermMu.Lock()
		activeTermRestore = nil
		activeTermMu.Unlock()
	}
}

// RestoreActiveTerminalState restores any saved terminal state (e.g. from an
// interrupted term.ReadPassword call) before forceful process termination.
func RestoreActiveTerminalState() {
	activeTermMu.Lock()
	fn := activeTermRestore
	activeTermRestore = nil
	activeTermMu.Unlock()
	if fn != nil {
		fn()
	}
}

func (p *Printer) callReadPassword(fd int) ([]byte, error) {
	if p.readPasswordFn != nil {
		return p.readPasswordFn(fd)
	}
	if st, err := term.GetState(fd); err == nil && st != nil {
		clearRestore := registerActiveTermRestore(func() {
			_ = term.Restore(fd, st)
		})
		defer clearRestore()
	}
	return term.ReadPassword(fd)
}

func (p *Printer) RegisterSecret(secret string) {
	if p != nil {
		p.secretRegistry().Register(secret)
	}
}

func (p *Printer) Secrets() []string {
	if p == nil {
		return nil
	}
	return p.secretRegistry().Secrets()
}

func (p *Printer) CloseLogger() {
	if p != nil && p.Logger != nil {
		_ = p.Logger.Close()
	}
}

func (p *Printer) LogPath() string {
	if p == nil || p.Logger == nil {
		return ""
	}
	return p.Logger.Path()
}

func (p *Printer) IsTTY() bool {
	return p != nil && p.IsTTYFunc != nil && p.IsTTYFunc()
}

func (p *Printer) Printf(format string, args ...any) {
	s := redact.ScrubLogText(fmt.Sprintf(format, args...), p.Secrets()...)
	fmt.Fprint(p.Out, p.trimJustClearedLeadingNewline(s))
}

func (p *Printer) Println(args ...any) {
	s := redact.ScrubLogText(fmt.Sprintln(args...), p.Secrets()...)
	fmt.Fprint(p.Out, p.trimJustClearedLeadingNewline(s))
}

func (p *Printer) Banner(title, subtitle string) {
	secrets := p.Secrets()
	safeTitle := redact.ScrubLogText(title, secrets...)
	safeSub := redact.ScrubLogText(subtitle, secrets...)
	leadNL := !p.consumeJustCleared()
	if p.RichStyle() {
		lines := []cardBufLine{{text: ansiBoldCyn + safeTitle + ansiReset}}
		if subtitle != "" {
			lines = append(lines, cardBufLine{text: ansiDim + safeSub + ansiReset})
		}
		renderBox(p.Out, boxSpec{
			borderColor: ansiCyan,
			maxOuter:    p.maxBoxOuterWidth(),
			leadNewline: leadNL,
			lines:       lines,
		})
	} else {
		fmt.Fprintf(p.Out, "============================================================\n  %s\n", safeTitle)
		if subtitle != "" {
			fmt.Fprintf(p.Out, "  %s\n", safeSub)
		}
		fmt.Fprintln(p.Out, "============================================================")
	}
	p.Logger.logPreScrubbed("banner", safeTitle+" | "+safeSub)
}

func (p *Printer) Step(index, total int, title string) {
	header := fmt.Sprintf("[%d/%d] %s", index, total, redact.ScrubLogText(title, p.Secrets()...))
	prefix := "\n"
	if p.consumeJustCleared() {
		prefix = ""
	}
	if p.RichStyle() {
		fmt.Fprintf(p.Out, "%s%s %s %s\n", prefix, ansiCyan+"╭─"+ansiReset, ansiBoldCyn+header+ansiReset, ansiCyan+p.ruleFill(header, defaultCardRuleWidth)+ansiReset)
	} else {
		fmt.Fprintf(p.Out, "%s%s\n", prefix, header)
	}
	p.Logger.logPreScrubbed("step", header)
}

func (p *Printer) emitStatus(level, richPrefix, plainPrefix, msg string) {
	redacted := p.trimJustClearedLeadingNewline(redact.ScrubLogText(msg, p.Secrets()...))
	if p.RichStyle() {
		fmt.Fprintf(p.Out, "  %s %s\n", richPrefix, redacted)
	} else {
		fmt.Fprintf(p.Out, "  %s %s\n", plainPrefix, redacted)
	}
	p.Logger.logPreScrubbed(level, redacted)
}

func (p *Printer) Info(msg string) { p.emitStatus("info", ansiCyan+"•"+ansiReset, "•", msg) }
func (p *Printer) OK(msg string) {
	p.emitStatus("ok", ansiBoldGrn+"✓"+ansiReset, i18n.T("[通过]", "[OK]"), msg)
}
func (p *Printer) Warn(msg string) {
	p.emitStatus("warn", ansiBoldYel+"⚠"+ansiReset, i18n.T("[提示]", "[WARN]"), msg)
}
func (p *Printer) Fail(msg string) {
	p.emitStatus("fail", ansiBoldRed+"✗"+ansiReset, i18n.T("[不通过]", "[FAIL]"), msg)
}

func readLineUnbuffered(r io.Reader) (string, error) {
	var buf []byte
	var one [1]byte
	for {
		n, err := r.Read(one[:])
		if n > 0 {
			buf = append(buf, one[0])
			if one[0] == '\n' {
				return strings.TrimSpace(string(buf)), nil
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) && len(buf) > 0 {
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

func (p *Printer) PromptLine(prompt string) (string, error) {
	defer TemporarilyRestoreQuickEdit()()
	fmt.Fprint(p.Out, p.trimJustClearedLeadingNewline(prompt))
	p.inputMu.Lock()
	defer p.inputMu.Unlock()
	r := p.ensureReaderLocked()
	if _, isTerm := p.terminalInputFD(); isTerm && r.Buffered() == 0 {
		return readLineUnbuffered(p.In)
	}
	return readLineFromBufio(r)
}

func (p *Printer) PromptSecret(prompt string) (string, error) {
	prompt = p.trimJustClearedLeadingNewline(prompt)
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

func (p *Printer) Confirm(prompt string) (bool, error) {
	if !p.IsTTY() {
		return false, &UserError{
			Title:    i18n.T("非交互终端下已拒绝自动写入", "Automatic write refused in non-interactive terminal"),
			Cause:    i18n.T("当前不是可交互终端（例如管道或重定向执行），为防止误改本机配置已主动停止。", "Standard input is not an interactive terminal (e.g., piped or redirected). Stopped to prevent unintended local config changes."),
			Fix:      []string{i18n.T("请在正常终端窗口中直接运行，或确认无误后附加 --yes 参数执行。", "Run directly in a normal terminal window, or pass --yes after verifying the options.")},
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
