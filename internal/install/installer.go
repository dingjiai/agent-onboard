package install

import (
	"context"
	"os"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/cmdutil"
)

const (
	DefaultNodeMirrorBase = "https://npmmirror.com/mirrors/node"
	DefaultNpmRegistry    = "https://registry.npmmirror.com"
)

// SelfBinaryName returns the platform-appropriate agent-onboard executable basename.
func SelfBinaryName(targetOS string) string {
	if strings.EqualFold(strings.TrimSpace(targetOS), "windows") {
		return "agent-onboard.exe"
	}
	return "agent-onboard"
}

// DefaultNodeMirrors is the ordered fallback list of portable Node.js release mirrors.
var DefaultNodeMirrors = []string{
	"https://npmmirror.com/mirrors/node",
	"https://mirrors.cloud.tencent.com/nodejs-release",
	"https://mirrors.tuna.tsinghua.edu.cn/nodejs-release",
	"https://nodejs.org/dist",
}

// DefaultNpmRegistries is the ordered fallback list of npm registries for CLI installation.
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

// DefaultCommandRunner runs a real OS command with NODE_OPTIONS unset and optional extra environment variables.
func DefaultCommandRunner(ctx context.Context, name string, args []string, extraEnv []string) (string, error) {
	cmd, err := cmdutil.PrepareCommandWithBaseEnv(ctx, name, args, cmdutil.UnsetEnv(os.Environ(), "NODE_OPTIONS"), extraEnv)
	if err != nil {
		return "", err
	}
	out, err := cmdutil.CombinedOutput(cmd)
	return string(out), err
}
