package claude

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
)

func (a *Adapter) findGitBash(ctx context.Context, deps agent.RuntimeDeps) (string, bool) {
	if a.FindGitBashFn != nil {
		return a.FindGitBashFn(ctx, deps)
	}
	return DetectGitBash(deps.LookPath)
}

// DetectGitBash probes for Git Bash (bash.exe) on Windows in the canonical read-only order:
//  1. CLAUDE_CODE_GIT_BASH_PATH environment variable
//  2. git.exe / git on PATH -> ..\bin\bash.exe / ..\usr\bin\bash.exe
//  3. Common Git for Windows install paths under ProgramFiles / ProgramFiles(x86) / LOCALAPPDATA
func DetectGitBash(lookPath func(string) (string, error)) (string, bool) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	return detectGitBashWith(os.Getenv, lookPath, os.Stat)
}

func detectGitBashWith(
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

	// 2. Infer from git.exe / git on PATH.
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
			// Handle mingw64\bin\git.exe -> ..\..\bin\bash.exe.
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

	// 3. Common Git for Windows installation locations.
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
