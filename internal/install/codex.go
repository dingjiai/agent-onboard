package install

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// CodexCLIInstaller installs @openai/codex into a user-level npm prefix via domestic npm mirror.
type CodexCLIInstaller struct {
	AppHome     string
	State       *state.State
	NpmRegistry string
	PathStore   PathStore
	Runner      CommandRunner
}

func (c *CodexCLIInstaller) ID() string          { return "codex-cli" }
func (c *CodexCLIInstaller) DisplayName() string { return "Codex CLI (@openai/codex)" }

// Install runs npm install -g @openai/codex against npmmirror into the user-owned npm-global prefix.
func (c *CodexCLIInstaller) Install(ctx context.Context) error {
	registry := strings.TrimSpace(c.NpmRegistry)
	if registry == "" {
		registry = DefaultNpmRegistry
	}
	npmGlobalDir := filepath.Join(c.AppHome, "npm-global")
	if err := os.MkdirAll(npmGlobalDir, 0o755); err != nil {
		return fmt.Errorf("创建 Codex 安装目录失败：%w", err)
	}

	npmBin, err := c.findNpmBinary()
	if err != nil {
		return err
	}

	runner := c.Runner
	if runner == nil {
		runner = DefaultCommandRunner
	}

	installCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	args := []string{
		"install", "-g", CodexNpmPackage,
		"--registry=" + registry,
		"--prefix", npmGlobalDir,
		"--no-audit",
		"--no-fund",
	}
	extraEnv := []string{
		"CI=1",
		"FORCE_COLOR=0",
		"npm_config_yes=true",
		"npm_config_update_notifier=false",
	}
	out, err := runner(installCtx, npmBin, args, extraEnv)
	if err != nil {
		return &ui.UserError{
			Title: "安装 Codex CLI 失败",
			Cause: fmt.Sprintf("npm 安装 %s 返回错误：%v", CodexNpmPackage, err),
			Fix: []string{
				"检查网络是否能访问国内 npm 镜像：" + registry,
				"如曾配置过异常代理，尝试关闭系统代理后重新运行。",
				"若输出提示权限/杀毒拦截，可临时放行用户目录：" + npmGlobalDir,
			},
			Err: fmt.Errorf("%w: %s", err, trimTail(out, 400)),
		}
	}

	binDir := npmGlobalDir
	if runtime.GOOS != "windows" {
		binDir = filepath.Join(npmGlobalDir, "bin")
	} else {
		// Remove npm's codex.ps1 shim so fresh Windows PowerShell (default Restricted policy)
		// invokes codex.cmd seamlessly without requiring Set-ExecutionPolicy or admin rights.
		_ = os.Remove(filepath.Join(npmGlobalDir, "codex.ps1"))
	}

	pathStore := c.PathStore
	if pathStore == nil {
		pathStore = DefaultUserPathStore()
	}
	added, err := AddUserPathEntries(pathStore, []string{binDir})
	if err != nil {
		return &ui.UserError{
			Title: "将 Codex CLI 加入用户 PATH 失败",
			Cause: err.Error(),
			Fix:   []string{"请手动将目录加入当前用户 PATH：" + binDir},
			Err:   err,
		}
	}

	codexBin := c.resolveInstalledCodex(binDir)
	verCtx, verCancel := context.WithTimeout(ctx, 15*time.Second)
	defer verCancel()
	verOut, verErr := runner(verCtx, codexBin, []string{"--version"}, nil)
	if verErr != nil {
		return &ui.UserError{
			Title: "Codex CLI 安装后验证失败",
			Cause: fmt.Sprintf("执行 %s --version 失败：%v（%s）", codexBin, verErr, strings.TrimSpace(verOut)),
			Fix:   []string{"请尝试重新打开一个终端窗口后输入 codex --version 检查。"},
			Err:   verErr,
		}
	}

	if c.State != nil {
		c.State.ManagedNpmDir = npmGlobalDir
		c.State.ManagedCodex = true
		for _, p := range added {
			c.State.AddPathEntry(p)
		}
	}
	return nil
}

// Uninstall removes the managed npm-global directory if Codex CLI was installed by agent-onboard.
func (c *CodexCLIInstaller) Uninstall(_ context.Context) error {
	npmDir := filepath.Join(c.AppHome, "npm-global")
	if c.State != nil && c.State.ManagedNpmDir != "" {
		npmDir = c.State.ManagedNpmDir
	}
	if err := os.RemoveAll(npmDir); err != nil {
		return fmt.Errorf("删除托管 Codex CLI 目录失败：%w", err)
	}
	if c.State != nil {
		c.State.ManagedCodex = false
		c.State.ManagedNpmDir = ""
	}
	return nil
}

func (c *CodexCLIInstaller) findNpmBinary() (string, error) {
	managedNode := filepath.Join(c.AppHome, "node")
	candidates := []string{
		filepath.Join(managedNode, "npm.cmd"),
		filepath.Join(managedNode, "npm.exe"),
		filepath.Join(managedNode, "npm"),
		filepath.Join(managedNode, "bin", "npm"),
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	if p, err := exec.LookPath("npm"); err == nil {
		return p, nil
	}
	return "", &ui.UserError{
		Title: "未找到可用的 npm 命令",
		Cause: "在托管 Node 目录和系统 PATH 中均未检测到 npm。",
		Fix:   []string{"请先重新运行 agent-onboard install 安装 Node.js 环境。"},
	}
}

func (c *CodexCLIInstaller) resolveInstalledCodex(binDir string) string {
	if runtime.GOOS == "windows" {
		for _, name := range []string{"codex.cmd", "codex.exe", "codex"} {
			p := filepath.Join(binDir, name)
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
		return filepath.Join(binDir, "codex.cmd")
	}
	return filepath.Join(binDir, "codex")
}

// CodexAppManualGuide returns clear Chinese installation instructions for Codex App on Windows
// since v1 detects and shares config with Codex App without auto-downloading it.
func CodexAppManualGuide() []string {
	return []string{
		"如果你更习惯图形界面，可随时安装 Windows 版 Codex / ChatGPT 桌面端：",
		"  • 方式一：打开系统自带的 Microsoft Store，搜索 ChatGPT / Codex（商店产品 ID：9PLM9XGG6VKS）并安装。",
		"  • 方式二：在管理员 PowerShell 中运行 winget install --id 9PLM9XGG6VKS -s msstore，或访问 https://chatgpt.com/download。",
		"  • 安装并启动后，它将自动共用本次写好的 Codex 配置（~/.codex），无需重复填写 Key。",
	}
}

func trimTail(s string, maxLen int) string {
	t := strings.TrimSpace(s)
	if len(t) <= maxLen {
		return t
	}
	return "..." + t[len(t)-maxLen:]
}
