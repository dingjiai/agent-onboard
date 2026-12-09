package engine

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// AgentConfigStatus summarizes read-only installation, configuration, and key presence
// for a single AI coding agent. Plaintext API keys are NEVER populated or emitted.
type AgentConfigStatus struct {
	AgentID        string   `json:"agent_id"`
	DisplayName    string   `json:"display_name"`
	ShortDesc      string   `json:"short_desc"`
	Installed      bool     `json:"installed"`
	Version        string   `json:"version,omitempty"`
	BinaryPath     string   `json:"binary_path,omitempty"`
	CompanionName  string   `json:"companion_name,omitempty"`
	CompanionFound bool     `json:"companion_found"`
	CompanionPath  string   `json:"companion_path,omitempty"`
	ConfigDir      string   `json:"config_dir,omitempty"`
	ConfigPaths    []string `json:"config_paths,omitempty"`
	ConfigExists   bool     `json:"config_exists"`
	Configured     bool     `json:"configured"`
	BaseURL        string   `json:"base_url,omitempty"`
	Model          string   `json:"model,omitempty"`
	KeyConfigured  bool     `json:"key_configured"`
	EnvKeyVars     []string `json:"env_key_vars,omitempty"`
	HasBackup      bool     `json:"has_backup"`
}

// SummaryItem is one row in the concise 6-item read-only device overview.
type SummaryItem struct {
	Key     string `json:"key"`
	Label   string `json:"label"`
	Status  string `json:"status"` // ok, warn, fail, muted
	Value   string `json:"value"`
	Subtext string `json:"subtext,omitempty"`
}

// DeviceSummary is the strictly read-only, secret-free device snapshot shared by
// both the CLI modular menu and the lightweight GUI workbench.
type DeviceSummary struct {
	Version           string                 `json:"version"`
	OSName            string                 `json:"os_name"`
	GOOS              string                 `json:"goos"`
	GOARCH            string                 `json:"goarch"`
	NodeFound         bool                   `json:"node_found"`
	NodeVersion       string                 `json:"node_version,omitempty"`
	NodeMajor         int                    `json:"node_major,omitempty"`
	NodePath          string                 `json:"node_path,omitempty"`
	MirrorReachable   bool                   `json:"mirror_reachable"`
	ProxyMode         string                 `json:"proxy_mode,omitempty"`
	Agents            []AgentConfigStatus    `json:"agents"`
	Components        []InstallComponentInfo `json:"components,omitempty"`
	CoreItems         []SummaryItem          `json:"core_items"`
	AdvancedItems     []detect.CheckItem     `json:"advanced_items"`
	AdvancedWarnCount int                    `json:"advanced_warn_count"`
	AdvancedFailCount int                    `json:"advanced_fail_count"`
	PrimaryFix        string                 `json:"primary_fix,omitempty"`
	OtherFixes        []string               `json:"other_fixes,omitempty"`
}

// InspectDevice performs a strictly read-only inspection of the current machine:
// OS, Node.js, registered AI agents (Codex CLI, Codex App, Claude Code),
// existing configuration files, key presence (never plaintext), and collapsible
// advanced diagnostics. It never modifies files and never fails on missing tools.
func (e *Engine) InspectDevice(ctx context.Context) (*DeviceSummary, error) {
	rep, agentDets, _, err := e.collectDoctor(ctx, DoctorOptions{})
	if err != nil {
		return nil, err
	}

	summary := &DeviceSummary{
		Version:         e.Version,
		OSName:          strings.TrimSpace(rep.OS.Display),
		GOOS:            rep.OS.GOOS,
		GOARCH:          rep.OS.GOARCH,
		NodeFound:       rep.NodeFound,
		NodeVersion:     rep.NodeVersion,
		NodeMajor:       rep.NodeMajor,
		NodePath:        rep.NodePath,
		MirrorReachable: rep.MirrorReachable,
		ProxyMode:       string(rep.Proxy.Mode),
	}
	if summary.OSName == "" {
		summary.OSName = fmt.Sprintf("%s/%s", rep.OS.GOOS, rep.OS.GOARCH)
	}

	targetOS := rep.OS.GOOS
	var codexStatus, claudeStatus *AgentConfigStatus

	for _, a := range e.registry().List() {
		meta := a.Meta()
		det := agentDets[meta.ID]
		deps := e.agentRuntimeDeps(a, nil, nil, targetOS, nil)

		st := AgentConfigStatus{
			AgentID:     meta.ID,
			DisplayName: meta.DisplayName,
			ShortDesc:   meta.ShortDesc,
		}
		if meta.ID == "codex" {
			st.CompanionName = "Codex App"
		}
		if det != nil {
			st.Installed = det.Installed
			st.Version = det.Version
			st.BinaryPath = det.BinaryPath
			st.CompanionFound = det.CompanionFound
			st.CompanionPath = det.CompanionPath
			st.Configured = det.Configured
		}

		if cfgHome, hErr := a.ConfigHome(deps); hErr == nil {
			st.ConfigDir = cfgHome
		}
		if w, wErr := a.Config(deps); wErr == nil && w != nil {
			st.ConfigPaths = w.TargetPaths()
			for _, p := range st.ConfigPaths {
				if info, sErr := os.Stat(p); sErr == nil && !info.IsDir() {
					st.ConfigExists = true
					break
				}
			}
			if bDir := strings.TrimSpace(w.BackupDir()); bDir != "" {
				if info, sErr := os.Stat(bDir); sErr == nil && info.IsDir() {
					st.HasBackup = true
				}
			}
			if cur, rErr := w.ReadCurrent(); rErr == nil && cur != nil {
				st.Configured = true
				st.BaseURL = strings.TrimSpace(cur.BaseURL)
				st.Model = strings.TrimSpace(cur.Model)
				if strings.TrimSpace(cur.APIKey) != "" {
					st.KeyConfigured = true
					e.UI.RegisterSecret(cur.APIKey)
				}
			}
		}

		for _, envVar := range meta.SecretEnvVars {
			if trimmed := strings.TrimSpace(envVar); trimmed != "" && strings.TrimSpace(os.Getenv(trimmed)) != "" {
				st.EnvKeyVars = append(st.EnvKeyVars, trimmed)
			}
		}

		summary.Agents = append(summary.Agents, st)
		summary.Components = append(summary.Components, InstallComponentInfo{
			ID: meta.ID, Kind: "cli", AgentID: meta.ID, DisplayName: meta.DisplayName,
			Description: meta.ShortDesc, Installed: st.Installed, Version: st.Version,
			Location: st.BinaryPath, RequiresNode: meta.MinNodeMajor > 0,
		})
		if meta.ID == "codex" {
			summary.Components = append(summary.Components, InstallComponentInfo{
				ID: ComponentIDCodexApp, Kind: "app", AgentID: meta.ID, DisplayName: "Codex App（桌面端）",
				Description: "OpenAI 官方图形界面桌面端，与 Codex CLI 共用 ~/.codex 配置",
				Installed:   st.CompanionFound, Location: st.CompanionPath,
			})
		}
		lastIdx := len(summary.Agents) - 1
		switch meta.ID {
		case "codex":
			codexStatus = &summary.Agents[lastIdx]
		case "claude":
			claudeStatus = &summary.Agents[lastIdx]
		}
	}

	// Build the concise 6-item core summary table:
	// 1. OS  2. Node.js  3. Codex CLI  4. Codex App  5. Claude Code  6. Config & API Key
	osStatus := string(ui.StatusOK)
	osValue := summary.OSName
	if summary.GOARCH != "" && !strings.Contains(strings.ToLower(osValue), strings.ToLower(summary.GOARCH)) {
		osValue = fmt.Sprintf("%s (%s)", osValue, summary.GOARCH)
	}
	if !rep.OS.Supported {
		osStatus = string(ui.StatusFail)
	}
	summary.CoreItems = append(summary.CoreItems, SummaryItem{
		Key:    "os",
		Label:  "操作系统",
		Status: osStatus,
		Value:  osValue,
	})

	nodeItem := SummaryItem{Key: "node", Label: "Node.js"}
	if rep.NodeFound {
		if rep.NodeMajor >= 18 {
			nodeItem.Status = string(ui.StatusOK)
			nodeItem.Value = rep.NodeVersion
		} else {
			nodeItem.Status = string(ui.StatusWarn)
			nodeItem.Value = fmt.Sprintf("%s（低于推荐 v18）", rep.NodeVersion)
		}
		nodeItem.Subtext = rep.NodePath
	} else {
		nodeItem.Status = string(ui.StatusMuted)
		nodeItem.Value = "未安装"
		nodeItem.Subtext = "安装 CLI 时会自动补齐便携版"
	}
	summary.CoreItems = append(summary.CoreItems, nodeItem)

	codexCLIItem := SummaryItem{Key: "codex_cli", Label: "Codex CLI"}
	if codexStatus != nil && codexStatus.Installed {
		codexCLIItem.Status = string(ui.StatusOK)
		codexCLIItem.Value = formatInstalledVersion(codexStatus.Version)
		codexCLIItem.Subtext = codexStatus.BinaryPath
	} else {
		codexCLIItem.Status = string(ui.StatusMuted)
		codexCLIItem.Value = "未安装"
	}
	summary.CoreItems = append(summary.CoreItems, codexCLIItem)

	codexAppItem := SummaryItem{Key: "codex_app", Label: "Codex App"}
	if codexStatus != nil && codexStatus.CompanionFound {
		codexAppItem.Status = string(ui.StatusOK)
		codexAppItem.Value = "已安装（桌面端）"
		codexAppItem.Subtext = codexStatus.CompanionPath
	} else {
		codexAppItem.Status = string(ui.StatusMuted)
		codexAppItem.Value = "未安装"
	}
	summary.CoreItems = append(summary.CoreItems, codexAppItem)

	claudeItem := SummaryItem{Key: "claude_cli", Label: "Claude Code"}
	if claudeStatus != nil && claudeStatus.Installed {
		claudeItem.Status = string(ui.StatusOK)
		claudeItem.Value = formatInstalledVersion(claudeStatus.Version)
		claudeItem.Subtext = claudeStatus.BinaryPath
	} else {
		claudeItem.Status = string(ui.StatusMuted)
		claudeItem.Value = "未安装"
	}
	summary.CoreItems = append(summary.CoreItems, claudeItem)

	summary.CoreItems = append(summary.CoreItems, buildConfigKeySummaryItem(summary.Agents))

	// Collect collapsible advanced details (disk, clock, proxy, mirror, permissions, Windows security, Git Bash, etc.)
	for _, item := range rep.Items {
		if isCoreSummaryDuplicateItem(item.Name) {
			continue
		}
		summary.AdvancedItems = append(summary.AdvancedItems, item)
		switch item.Status {
		case detect.StatusWarn:
			summary.AdvancedWarnCount++
		case detect.StatusFail:
			summary.AdvancedFailCount++
		}
	}
	summary.PrimaryFix, summary.OtherFixes = selectDoctorFixes(summary.AdvancedItems)

	return summary, nil
}

func formatInstalledVersion(ver string) string {
	trimmed := strings.TrimSpace(ver)
	if trimmed == "" {
		return "已安装"
	}
	return "已安装 " + trimmed
}

func buildConfigKeySummaryItem(agents []AgentConfigStatus) SummaryItem {
	item := SummaryItem{
		Key:   "config_key",
		Label: "配置与密钥",
	}
	var readyParts []string
	var partialParts []string
	var subParts []string

	for _, ag := range agents {
		short := strings.TrimSpace(strings.TrimSuffix(ag.DisplayName, " CLI"))
		switch {
		case ag.Configured && ag.KeyConfigured:
			readyParts = append(readyParts, short+" 已就绪")
			desc := short
			if ag.Model != "" {
				desc += " " + ag.Model
			}
			if ag.BaseURL != "" {
				desc += " @ " + ag.BaseURL
			}
			subParts = append(subParts, desc)
		case ag.ConfigExists || len(ag.EnvKeyVars) > 0:
			if len(ag.EnvKeyVars) > 0 && !ag.ConfigExists {
				partialParts = append(partialParts, short+" 仅环境变量("+strings.Join(ag.EnvKeyVars, ",")+")")
			} else {
				partialParts = append(partialParts, short+" 配置不完整")
			}
		}
	}

	switch {
	case len(readyParts) > 0 && len(partialParts) == 0:
		item.Status = string(ui.StatusOK)
		item.Value = strings.Join(readyParts, " · ")
	case len(readyParts) > 0 && len(partialParts) > 0:
		item.Status = string(ui.StatusWarn)
		item.Value = strings.Join(append(readyParts, partialParts...), " · ")
	case len(partialParts) > 0:
		item.Status = string(ui.StatusWarn)
		item.Value = strings.Join(partialParts, " · ")
	default:
		item.Status = string(ui.StatusMuted)
		item.Value = "未配置（无本地配置与密钥）"
	}

	if len(subParts) > 0 {
		item.Subtext = strings.Join(subParts, " | ")
	}
	return item
}

func isCoreSummaryDuplicateItem(name string) bool {
	trimmed := strings.TrimSpace(name)
	switch trimmed {
	case "操作系统", "Node.js", "Codex CLI", "Codex App（桌面端）", "Claude Code CLI":
		return true
	default:
		return false
	}
}

// RenderDeviceSummary renders the concise 6-item read-only device card in the CLI,
// with optional expansion of advanced host/network/security details.
func (e *Engine) RenderDeviceSummary(summary *DeviceSummary, showAdvanced bool) {
	if summary == nil || e.UI == nil {
		return
	}
	rows := make([]ui.CardRow, 0, len(summary.CoreItems))
	for _, it := range summary.CoreItems {
		rows = append(rows, ui.CardRow{
			Label:   it.Label,
			Value:   it.Value,
			Status:  ui.StatusKind(it.Status),
			Subtext: it.Subtext,
		})
	}

	e.UI.CardStart("设备环境检测（纯只读）")
	e.UI.CardRows(rows)
	e.UI.CardEnd()

	if !showAdvanced {
		if summary.AdvancedFailCount > 0 {
			e.UI.Fail(fmt.Sprintf("高级详情中有 %d 项异常、%d 项提醒（如权限/网络/系统安全），输入 d 可展开查看。", summary.AdvancedFailCount, summary.AdvancedWarnCount))
		} else if summary.AdvancedWarnCount > 0 {
			e.UI.Warn(fmt.Sprintf("高级详情中有 %d 项提醒（如磁盘/代理/系统策略），输入 d 可展开查看。", summary.AdvancedWarnCount))
		} else if len(summary.AdvancedItems) > 0 {
			e.UI.Muted(fmt.Sprintf("高级详情（网络镜像、磁盘、权限、系统安全等 %d 项）全部正常，输入 d 可展开查看。", len(summary.AdvancedItems)))
		}
		return
	}

	e.UI.CardStart("高级检测详情")
	advRows := make([]ui.CardRow, 0, len(summary.AdvancedItems))
	for _, it := range summary.AdvancedItems {
		st := ui.StatusOK
		switch it.Status {
		case detect.StatusWarn:
			st = ui.StatusWarn
		case detect.StatusFail:
			st = ui.StatusFail
		}
		advRows = append(advRows, ui.CardRow{
			Label:  it.Name,
			Value:  it.Detail,
			Status: st,
		})
	}
	e.UI.CardRows(advRows)
	e.UI.CardEnd()

	if summary.PrimaryFix != "" {
		e.UI.Warn("主要建议：" + summary.PrimaryFix)
		for _, fix := range summary.OtherFixes {
			e.UI.Muted("  • " + fix)
		}
	}
}
