package install

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
)

// CodexCLIInstaller installs @openai/codex into a user-level npm prefix via domestic/official npm registries.
// It is a thin backward-compatible wrapper around NpmPackageInstaller.
type CodexCLIInstaller struct {
	AppHome       string
	State         *state.State
	NpmRegistry   string
	NpmRegistries []string
	ProxyConfig   *netutil.ProxyConfig
	PathStore     PathStore
	Runner        CommandRunner
	LookPath      func(file string) (string, error)
}

func (c *CodexCLIInstaller) ID() string          { return "codex-cli" }
func (c *CodexCLIInstaller) DisplayName() string { return "Codex CLI (@openai/codex)" }

func (c *CodexCLIInstaller) asNpmInstaller() *NpmPackageInstaller {
	installDir := filepath.Join(c.AppHome, "npm-global")
	if c.State != nil && strings.TrimSpace(c.State.ManagedNpmDir) != "" {
		installDir = strings.TrimSpace(c.State.ManagedNpmDir)
	}
	return &NpmPackageInstaller{
		AppHome:        c.AppHome,
		InstallDir:     installDir,
		PackageName:    CodexNpmPackage,
		BinaryName:     "codex",
		DisplayNameStr: "Codex CLI",
		AgentID:        "codex",
		State:          c.State,
		NpmRegistry:    c.NpmRegistry,
		NpmRegistries:  c.NpmRegistries,
		ProxyConfig:    c.ProxyConfig,
		PathStore:      c.PathStore,
		Runner:         c.Runner,
		LookPath:       c.LookPath,
	}
}

func (c *CodexCLIInstaller) Install(ctx context.Context) error {
	inst := c.asNpmInstaller()
	inst.InstallDir = filepath.Join(c.AppHome, "npm-global")
	return inst.Install(ctx)
}

func (c *CodexCLIInstaller) Uninstall(ctx context.Context) error {
	return c.asNpmInstaller().Uninstall(ctx)
}

func (c *CodexCLIInstaller) findNpmCommand() (string, []string, error) {
	return c.asNpmInstaller().findNpmCommand()
}

func (c *CodexCLIInstaller) resolveInstalledCodex(binDir string) string {
	return c.asNpmInstaller().resolveInstalledBinary(binDir)
}

// PinCodexCmdToManagedNode delegates to PinNpmCmdToManagedNode for backward compatibility.
func PinCodexCmdToManagedNode(cmdPath, managedNodeDir string) error {
	return PinNpmCmdToManagedNode(cmdPath, managedNodeDir)
}

// CodexAppManualGuide returns clear Chinese installation instructions for Codex App on Windows
// since agent-onboard detects and shares config with Codex App without auto-downloading it.
func CodexAppManualGuide() []string {
	return []string{
		"如果你更习惯图形界面，可随时安装 Windows 版 Codex / ChatGPT 桌面端：",
		"  • 方式一：打开系统自带的 Microsoft Store，搜索 ChatGPT / Codex（商店产品 ID：9PLM9XGG6VKS）并安装。",
		"  • 方式二：在管理员 PowerShell 中运行 winget install --id 9PLM9XGG6VKS -s msstore，或访问 https://chatgpt.com/download。",
		"  • 安装并启动后，它将自动共用本次写好的 Codex 配置（~/.codex），无需重复填写 Key。",
	}
}
