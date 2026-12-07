package install

import (
	"context"
	"os/exec"
)

const (
	DefaultNodeMirrorBase = "https://npmmirror.com/mirrors/node"
	DefaultNpmRegistry    = "https://registry.npmmirror.com"
	CodexNpmPackage       = "@openai/codex"
)

// DefaultNodeMirrors is the ordered fallback list of portable Node.js release mirrors.
var DefaultNodeMirrors = []string{
	"https://npmmirror.com/mirrors/node",
	"https://mirrors.cloud.tencent.com/nodejs-release",
	"https://mirrors.tuna.tsinghua.edu.cn/nodejs-release",
	"https://nodejs.org/dist",
}

// DefaultNpmRegistries is the ordered fallback list of npm registries for Codex CLI installation.
var DefaultNpmRegistries = []string{
	"https://registry.npmmirror.com",
	"https://mirrors.cloud.tencent.com/npm",
	"https://registry.npmjs.org",
}

// Installer is the strategy interface for installing and uninstalling tools.
type Installer interface {
	ID() string
	DisplayName() string
	Install(ctx context.Context) error
	Uninstall(ctx context.Context) error
}

// CommandRunner executes external commands; injectable for isolated unit tests.
type CommandRunner func(ctx context.Context, name string, args []string, extraEnv []string) (string, error)

// DefaultCommandRunner runs a real OS command with optional extra environment variables.
func DefaultCommandRunner(ctx context.Context, name string, args []string, extraEnv []string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if len(extraEnv) > 0 {
		cmd.Env = append(cmd.Environ(), extraEnv...)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}
