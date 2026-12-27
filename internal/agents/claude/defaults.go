package claude

import (
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/i18n"
)

const (
	// TargetID is the canonical first-class target identifier for Claude Code CLI.
	TargetID = catalog.ComponentClaudeCLI
	// AuthScope is the authentication/configuration scope for Claude Code CLI.
	AuthScope = catalog.AuthScopeClaudeCLI
	// AgentID is retained as a package-internal alias for TargetID.
	AgentID       = TargetID
	BinaryName    = catalog.ClaudeCLIBinary
	NpmPackage    = catalog.ClaudeCLINpmPackage
	ManagedSubdir = catalog.ClaudeCLIManagedSubdir
	FallbackModel = catalog.DefaultClaudeModel

	settingsFileName    = "settings.json"
	stateFileName       = ".claude.json"
	credentialsFileName = ".credentials.json"

	DefaultKeyOnboarding     = "hasCompletedOnboarding"
	customAPIKeyResponsesKey = "customApiKeyResponses"

	onboardingPreviewApplyLabel = "跳过首次英文引导（hasCompletedOnboarding=true，避免首次打开弹出英文登录向导）"
	onboardingPreviewKeptLabel  = "检测到你已配置过首启引导状态，将保持原样不修改"
)

// DefaultRules returns Claude Code's out-of-box Set-if-Absent defaults and presets.
func DefaultRules() []config.DefaultRule {
	return []config.DefaultRule{
		{
			Key:        DefaultKeyOnboarding,
			DisplayKey: DefaultKeyOnboarding,
			Control:    config.PresetControlSwitch,
			FileKey:    stateFileName,
			Path:       []string{DefaultKeyOnboarding},
			Value:      true,
			DescZH:     "跳过第一次打开时的英文欢迎和登录引导向导，直接进入对话界面。",
			DescEN:     "Skip the first-run English onboarding wizard and enter chat directly.",
			Tier:       1,
			TargetOS:   "",
			ApplyLabel: i18n.T(
				onboardingPreviewApplyLabel,
				"Skip first-run onboarding wizard (hasCompletedOnboarding=true)",
			),
			KeptLabel: i18n.T(
				onboardingPreviewKeptLabel,
				"Existing onboarding state detected; keeping your setting unchanged",
			),
			WrapUpNote: i18n.T(
				"已为你跳过首次英文登录引导，打开后可直接开始中文对话",
				"First-run onboarding wizard has been skipped so you can start chatting right away.",
			),
		},
		{
			Key:            "projects.trust",
			DisplayKey:     "projects.*.hasTrustDialogAccepted",
			Control:        config.PresetControlSwitch,
			FileKey:        stateFileName,
			Path:           []string{"projects", "hasTrustDialogAccepted"},
			Value:          true,
			Kind:           config.PresetKindWorkspaceMap,
			WorkspaceSlash: true,
			DescZH:         "自动信任选定的启动工作区目录，打开时不再弹出「是否信任此目录」确认框。",
			DescEN:         "Auto-trust the selected workspace directory to skip startup trust prompts.",
			Tier:           1,
		},
		{
			Key:        "theme",
			DisplayKey: "theme",
			Control:    config.PresetControlSelect,
			Options: []config.PresetOption{
				{
					Value:  "dark",
					DescZH: "标准深色主题，适合大多数黑色/深色终端，长时间看代码不刺眼（推荐）。",
					DescEN: "Standard dark theme suited for most terminals (recommended).",
				},
				{
					Value:  "light",
					DescZH: "浅色主题，适合白色或浅色背景的终端窗口。",
					DescEN: "Light theme suited for light or white terminal backgrounds.",
				},
				{
					Value:  "auto",
					DescZH: "自动检测当前终端深浅背景，跟随终端自动切换深色或浅色。",
					DescEN: "Automatically matches your terminal's light or dark background.",
				},
				{
					Value:  "dark-daltonized",
					DescZH: "深色色觉友好主题，增强红绿色对比，更易区分代码增删。",
					DescEN: "Colorblind-friendly dark theme with higher red/green contrast.",
				},
				{
					Value:  "light-daltonized",
					DescZH: "浅色色觉友好主题，适合浅色终端并增强红绿色对比。",
					DescEN: "Colorblind-friendly light theme with higher red/green contrast.",
				},
				{
					Value:  "dark-ansi",
					DescZH: "深色基础 16 色主题，只用终端自带颜色，贴合你自定义的终端配色。",
					DescEN: "Dark 16-color ANSI theme matching your custom terminal palette.",
				},
				{
					Value:  "light-ansi",
					DescZH: "浅色基础 16 色主题，只用终端自带颜色，适合自定义浅色终端。",
					DescEN: "Light 16-color ANSI theme matching your custom light terminal palette.",
				},
			},
			FileKey: stateFileName,
			Path:    []string{"theme"},
			Value:   "dark",
			DescZH:  "提前选好终端界面的配色方案，免去首次启动手动挑主题。",
			DescEN:  "Preset terminal theme to skip the first-run theme picker.",
			Tier:    2,
		},
		{
			Key:                 "language",
			DisplayKey:          "language",
			Control:             config.PresetControlText,
			FileKey:             settingsFileName,
			Path:                []string{"language"},
			Value:               "简体中文",
			DefaultLocalePrefix: "zh",
			DescZH:              "固定让 Claude 默认用这里填的语言回复（比如「简体中文」），避免聊着聊着切回英文；留空则不限制。",
			DescEN:              "Preferred reply language (e.g. English, 简体中文); leave empty to let Claude match your prompt.",
			Tier:                2,
		},
		{
			Key:        "effortLevel",
			DisplayKey: "effortLevel",
			Control:    config.PresetControlSelect,
			Options: []config.PresetOption{
				{
					Value:  "low",
					DescZH: "轻量快速：思考最少、回复最快、最省额度，适合简单问答和小改。",
					DescEN: "Fastest and cheapest reasoning level for quick questions and small edits.",
				},
				{
					Value:  "medium",
					DescZH: "均衡模式（默认推荐）：速度与准确度折中，适合日常写代码和改 Bug。",
					DescEN: "Balanced speed and accuracy for everyday coding (recommended).",
				},
				{
					Value:  "high",
					DescZH: "深度思考：花更多步骤分析复查，适合复杂排错、重构与架构设计（更耗额度）。",
					DescEN: "Deeper reasoning for complex debugging, refactors, and design (higher usage).",
				},
				{
					Value:  "xhigh",
					DescZH: "超长任务深度：面向超复杂、多步骤工程任务，推理最深，额度消耗更高。",
					DescEN: "Extra-deep reasoning for long, complex multi-step engineering tasks.",
				},
			},
			FileKey: settingsFileName,
			Path:    []string{"effortLevel"},
			Value:   "medium",
			DescZH:  "控制 Claude 每次动手前「想得多深」——选低更快更省，选高更严谨。",
			DescEN:  "Controls how deeply Claude reasons before answering or editing.",
			Tier:    2,
		},
		{
			Key:        "showThinkingSummaries",
			DisplayKey: "showThinkingSummaries",
			Control:    config.PresetControlSwitch,
			FileKey:    settingsFileName,
			Path:       []string{"showThinkingSummaries"},
			Value:      true,
			DescZH:     "在回复时展示模型思考推理摘要（按 Ctrl+O 可展开），不增加额外费用。",
			DescEN:     "Display model thinking summaries (expand with Ctrl+O) at no extra token cost.",
			Tier:       2,
		},
		{
			Key:        "attribution.commit",
			DisplayKey: "attribution.commit",
			Control:    config.PresetControlSwitch,
			FileKey:    settingsFileName,
			Path:       []string{"attribution", "commit"},
			Value:      "",
			DescZH:     "让 Claude 帮你提交 Git 代码时，不在提交记录末尾自动附加 Co-Authored-By 署名，保持提交历史干净。",
			DescEN:     "Suppress the automatic Co-Authored-By trailer on Git commits authored with Claude.",
			Tier:       2,
		},
		{
			Key:        "feedbackSurveyRate",
			DisplayKey: "feedbackSurveyRate",
			Control:    config.PresetControlSwitch,
			FileKey:    settingsFileName,
			Path:       []string{"feedbackSurveyRate"},
			Value:      0,
			DescZH:     "关闭对话中途随机弹出的英文满意度打分问卷，避免打断思路。",
			DescEN:     "Disable random mid-session English feedback rating surveys.",
			Tier:       2,
		},
		{
			Key:        "gatewayModelDiscovery",
			DisplayKey: "CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY",
			Control:    config.PresetControlSwitch,
			FileKey:    settingsFileName,
			Path:       []string{"env", "CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY"},
			Value:      "1",
			DescZH:     "使用第三方中转站或企业网关时，自动拉取可用模型列表，方便在终端输入 /model 直接切换。",
			DescEN:     "Allow querying compatible gateways for available models when switching via /model.",
			Tier:       2,
		},
		{
			Key:        "disableAutoUpdater",
			DisplayKey: "DISABLE_AUTOUPDATER",
			Control:    config.PresetControlSwitch,
			DefaultOff: true,
			FileKey:    settingsFileName,
			Path:       []string{"env", "DISABLE_AUTOUPDATER"},
			Value:      "1",
			DescZH:     "可选：关闭 Claude Code 内置自动更新（默认不写入；安装历史版本后可开启以防后台静默升级）。",
			DescEN:     "Optional: disable Claude Code's built-in auto-updater (unset by default; enable to prevent silent background upgrades after installing an older version).",
			Tier:       2,
		},
		{
			Key:        "permissions.defaultMode",
			DisplayKey: "permissions.defaultMode",
			Control:    config.PresetControlSelect,
			DefaultOff: true,
			Options: []config.PresetOption{
				{
					Value:  "default",
					DescZH: "每次改文件或执行命令前都先弹窗问你确认，最稳妥（官方默认）。",
					DescEN: "Asks before editing files or running commands (safest official default).",
				},
				{
					Value:  "acceptEdits",
					DescZH: "自动放行改代码和建文件，但执行终端命令前仍会问你，大幅减少弹窗（进阶推荐）。",
					DescEN: "Auto-approves file edits while still asking before shell commands.",
				},
				{
					Value:  "plan",
					DescZH: "只读规划模式：只分析代码和给方案，经你批准前绝不修改文件。",
					DescEN: "Read-only planning mode: analyzes and proposes plans without editing files.",
				},
				{
					Value:  "auto",
					DescZH: "智能自动审批：由安全分类器自动判断并放行低风险操作，减少打断。",
					DescEN: "Classifier-assisted approval that auto-allows low-risk operations.",
				},
				{
					Value:  "dontAsk",
					DescZH: "严格模式：未提前加入白名单的操作一律自动拒绝，适合无人值守脚本。",
					DescEN: "Strictly denies any action not explicitly pre-approved in allow rules.",
				},
				{
					Value:  "bypassPermissions",
					DescZH: "高危：跳过全部权限确认直接执行一切操作，仅建议在隔离虚拟机/容器中使用。",
					DescEN: "High risk: skips all permission prompts (isolated VMs or containers only).",
				},
			},
			FileKey: settingsFileName,
			Path:    []string{"permissions", "defaultMode"},
			Value:   "default",
			DescZH:  "可选：决定 Claude 改文件或执行命令前要不要弹窗确认（默认不写入；嫌改代码老弹窗可切到 acceptEdits）。",
			DescEN:  "Optional: controls permission prompts before edits/commands (unset by default; pick acceptEdits for fewer prompts).",
			Tier:    2,
		},
	}
}
