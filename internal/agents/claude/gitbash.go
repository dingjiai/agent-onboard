package claude

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/state"
)

var reSimpleSemVer = regexp.MustCompile(`\b(\d+\.\d+(?:\.\d+)?)\b`)

// ProbeGitBashVersion extracts a concise SemVer version (e.g. "2.56.1") for a detected
// Windows Git Bash installation:
//  1. Zero-process fast path: reads persisted runtime version from state.json for managed PortableGit.
//  2. Companion git.exe --version (preferred, reflects Git for Windows release) with 1.5s timeout.
//  3. Fallback bash.exe --version first line with 1.5s timeout.
func ProbeGitBashVersion(ctx context.Context, appHome, bashPath string) string {
	cleanBash := filepath.Clean(strings.TrimSpace(bashPath))
	if cleanBash == "" {
		return ""
	}
	if managedDir := install.RuntimeDir(strings.TrimSpace(appHome), "git"); managedDir != "" && fsutil.IsSameOrDescendant(managedDir, cleanBash) {
		if st, err := state.LoadReadOnly(appHome, ""); err == nil && st != nil {
			if rt := st.Runtimes["git"]; rt != nil {
				if v := extractFirstSemVer(rt.Version); v != "" {
					return v
				}
			}
		}
	}

	// Locate sibling git.exe relative to <gitRoot>\bin\bash.exe or <gitRoot>\usr\bin\bash.exe.
	bashDir := filepath.Dir(cleanBash)
	parent := filepath.Dir(bashDir)
	grandParent := filepath.Dir(parent)
	gitCandidates := []string{
		filepath.Join(parent, "cmd", "git.exe"),
		filepath.Join(parent, "bin", "git.exe"),
		filepath.Join(grandParent, "cmd", "git.exe"),
		filepath.Join(grandParent, "bin", "git.exe"),
		filepath.Join(bashDir, "git.exe"),
	}
	for _, cand := range gitCandidates {
		if isRealExecutableFile(cand) {
			if v := runVersionProbeSemVer(ctx, cand, "--version"); v != "" {
				return v
			}
			break
		}
	}
	if isRealExecutableFile(cleanBash) {
		return runVersionProbeSemVer(ctx, cleanBash, "--version")
	}
	return ""
}

func isRealExecutableFile(path string) bool {
	info, err := os.Stat(path)
	// Real Windows .exe binaries exceed 1 KiB; skipping tiny placeholder files keeps unit tests fast & clean.
	return err == nil && !info.IsDir() && info.Size() > 1024
}

func runVersionProbeSemVer(ctx context.Context, exePath, arg string) string {
	if ctx == nil {
		ctx = context.Background()
	}
	pCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	cmd, err := cmdutil.PrepareCommand(pCtx, exePath, []string{arg}, nil)
	if err != nil {
		return ""
	}
	out, err := cmdutil.Output(cmd)
	if err != nil {
		return ""
	}
	firstLine, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return extractFirstSemVer(firstLine)
}

func extractFirstSemVer(raw string) string {
	m := reSimpleSemVer.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) >= 2 {
		return m[1]
	}
	return ""
}

func (a *Adapter) findGitBash(ctx context.Context, deps agent.RuntimeDeps) (string, bool) {
	if a.FindGitBashFn != nil {
		return a.FindGitBashFn(ctx, deps)
	}
	return DetectGitBashIn(deps.AppHome, deps.LookPath)
}

// DetectGitBash probes for Git Bash (bash.exe) on Windows in the canonical read-only order:
//  1. CLAUDE_CODE_GIT_BASH_PATH environment variable
//  2. git.exe / git on PATH -> ..\bin\bash.exe / ..\usr\bin\bash.exe
//  3. Common Git for Windows install paths under ProgramFiles / ProgramFiles(x86) / LOCALAPPDATA
func DetectGitBash(lookPath func(string) (string, error)) (string, bool) {
	return DetectGitBashIn("", lookPath)
}

// DetectGitBashIn probes for Git Bash on Windows, also checking managed PortableGit under
// <appHome>/runtimes/git while rejecting Windows' built-in System32\bash.exe WSL launcher shim.
func DetectGitBashIn(appHome string, lookPath func(string) (string, error)) (string, bool) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	return detectGitBashInWith(appHome, os.Getenv, lookPath, os.Stat)
}

func detectGitBashWith(
	getenv func(string) string,
	lookPath func(string) (string, error),
	stat func(string) (os.FileInfo, error),
) (string, bool) {
	return detectGitBashInWith("", getenv, lookPath, stat)
}

func isWSLSystemBash(p string) bool {
	norm := strings.ToLower(strings.ReplaceAll(filepath.Clean(strings.TrimSpace(p)), "/", `\`))
	return strings.HasSuffix(norm, `\windows\system32\bash.exe`) ||
		strings.HasSuffix(norm, `\windows\sysnative\bash.exe`) ||
		strings.HasSuffix(norm, `\windows\syswow64\bash.exe`) ||
		strings.Contains(norm, `\windowsapps\bash.exe`)
}

func detectGitBashInWith(
	appHome string,
	getenv func(string) string,
	lookPath func(string) (string, error),
	stat func(string) (os.FileInfo, error),
) (string, bool) {
	isFile := func(path string) (string, bool) {
		trimmed := strings.TrimSpace(strings.Trim(strings.TrimSpace(path), `"`))
		if trimmed == "" {
			return "", false
		}
		clean := filepath.Clean(trimmed)
		if isWSLSystemBash(clean) {
			return "", false
		}
		info, err := stat(clean)
		if err != nil || info == nil || info.IsDir() {
			return "", false
		}
		return clean, true
	}

	// 1. Explicit CLAUDE_CODE_GIT_BASH_PATH env var.
	if p, ok := isFile(getenv("CLAUDE_CODE_GIT_BASH_PATH")); ok {
		return p, true
	}

	// 2. Managed portable Git Bash under <AppHome>/runtimes/git.
	if trimmedHome := strings.TrimSpace(appHome); trimmedHome != "" {
		gitDir := install.RuntimeDir(trimmedHome, "git")
		for _, cand := range []string{
			filepath.Join(gitDir, "bin", "bash.exe"),
			filepath.Join(gitDir, "usr", "bin", "bash.exe"),
		} {
			if p, ok := isFile(cand); ok {
				return p, true
			}
		}
	}

	// 3. Infer from git.exe / git on PATH.
	if lookPath != nil {
		var gitPath string
		for _, bin := range []string{"git.exe", "git"} {
			if found, err := lookPath(bin); err == nil && strings.TrimSpace(found) != "" {
				gitPath = filepath.Clean(strings.TrimSpace(found))
				break
			}
		}
		if gitPath != "" {
			gitDir := filepath.Dir(gitPath)
			gitRoot := filepath.Dir(gitDir)
			candidates := []string{
				filepath.Join(gitRoot, "bin", "bash.exe"),
				filepath.Join(gitRoot, "usr", "bin", "bash.exe"),
				filepath.Join(gitDir, "bash.exe"),
			}
			if grandParent := filepath.Dir(gitRoot); grandParent != "" && grandParent != gitRoot {
				candidates = append(candidates,
					filepath.Join(grandParent, "bin", "bash.exe"),
					filepath.Join(grandParent, "usr", "bin", "bash.exe"),
				)
			}
			for _, cand := range candidates {
				if p, ok := isFile(cand); ok {
					return p, true
				}
			}
		}
	}

	// 4. Common Git for Windows installation locations.
	var commonCandidates []string
	if pf := strings.TrimSpace(getenv("ProgramFiles")); pf != "" {
		commonCandidates = append(commonCandidates,
			filepath.Join(pf, "Git", "bin", "bash.exe"),
			filepath.Join(pf, "Git", "usr", "bin", "bash.exe"),
		)
	}
	if pf86 := strings.TrimSpace(getenv("ProgramFiles(x86)")); pf86 != "" {
		commonCandidates = append(commonCandidates,
			filepath.Join(pf86, "Git", "bin", "bash.exe"),
			filepath.Join(pf86, "Git", "usr", "bin", "bash.exe"),
		)
	}
	if localApp := strings.TrimSpace(getenv("LOCALAPPDATA")); localApp != "" {
		commonCandidates = append(commonCandidates,
			filepath.Join(localApp, "Programs", "Git", "bin", "bash.exe"),
			filepath.Join(localApp, "Programs", "Git", "usr", "bin", "bash.exe"),
		)
	}
	for _, cand := range commonCandidates {
		if p, ok := isFile(cand); ok {
			return p, true
		}
	}

	return "", false
}
