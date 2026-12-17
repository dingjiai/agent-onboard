package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/engine"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/inspect"
	"github.com/dingjiai/agent-onboard/internal/selfupdate"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

const selfUpdateCheckTimeout = 5 * time.Second

func menuRegistry(eng *engine.Engine) *agent.Registry {
	if eng != nil && eng.Registry != nil {
		return eng.Registry
	}
	return agent.NewRegistry()
}

func allowedDigits(maxChoice int) string {
	var b strings.Builder
	b.WriteByte('0')
	for i := 1; i <= maxChoice && i <= 9; i++ {
		b.WriteByte(byte('0' + i))
	}
	return b.String()
}

func promptNumberChoice(p *ui.Printer, prompt string, maxChoice int) (choice int, readErr error) {
	if maxChoice >= 1 && maxChoice <= 9 {
		ch, err := p.PromptKey(prompt, allowedDigits(maxChoice), false)
		if err != nil {
			return 0, err
		}
		if ch >= '1' && ch <= byte('0'+maxChoice) {
			return int(ch - '0'), nil
		}
		return 0, nil
	}
	for attempt := 1; attempt <= 3; attempt++ {
		raw, err := p.PromptLine(prompt)
		if err != nil {
			return 0, err
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || trimmed == "0" {
			return 0, nil
		}
		if idx, err := strconv.Atoi(trimmed); err == nil && idx >= 1 && idx <= maxChoice {
			return idx, nil
		}
		p.Warn(i18n.Tf("请输入 0 到 %d 之间的数字编号。", "Please enter a number between 0 and %d.", maxChoice))
	}
	return 0, nil
}

func waitReturnToMain(p *ui.Printer) error {
	_, err := p.PromptKey(
		i18n.T("\n  按回车或 [0] 返回主菜单...", "\n  Press Enter or [0] to return to main menu..."),
		"0",
		true,
	)
	return err
}

func normalizeMenuExitErr(err error) error {
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	return nil
}

// RunInteractiveMenu handles zero-argument invocation: in an interactive terminal it opens
// the minimalist borderless main menu; in non-TTY scripts it prompts the caller to use
// explicit subcommands (doctor, install, configure, verify, login, uninstall).
func RunInteractiveMenu(ctx context.Context, eng *engine.Engine) error {
	if err := eng.EnsureDefaults(); err != nil {
		return err
	}
	if !eng.UI.IsTTY() {
		return &ui.UserError{
			Title: i18n.T("非交互终端请使用明确子命令", "Use an explicit subcommand in non-interactive mode"),
			Cause: i18n.T("当前标准输入不是交互式终端，无法打开交互主菜单。", "Standard input is not a TTY; interactive menu cannot be displayed."),
			Fix:   []string{i18n.T("运行 agent-onboard --help 查看所有独立子命令（doctor / install / configure / verify / login / uninstall）。", "Run `agent-onboard --help` to see all subcommands (doctor / install / configure / verify / login / uninstall).")},
		}
	}
	return runModularMenu(ctx, eng)
}

func formatMenuVersion(ver string) string {
	trimmed := strings.TrimSpace(ver)
	if trimmed == "" {
		return ""
	}
	if !strings.HasPrefix(trimmed, "v") && !strings.HasPrefix(trimmed, "V") {
		return "v" + trimmed
	}
	return trimmed
}

func sortTargetsLikeGUI(targets []engine.TargetStatus) []engine.TargetStatus {
	if len(targets) <= 1 {
		return targets
	}
	var groupOrder []string
	grouped := make(map[string][]engine.TargetStatus, len(targets))
	for _, tg := range targets {
		gid := tg.GroupID
		if gid == "" {
			gid = tg.TargetID
		}
		if _, seen := grouped[gid]; !seen {
			groupOrder = append(groupOrder, gid)
		}
		grouped[gid] = append(grouped[gid], tg)
	}
	out := make([]engine.TargetStatus, 0, len(targets))
	for _, gid := range groupOrder {
		items := grouped[gid]
		for _, tg := range items {
			if tg.Kind == string(catalog.TargetKindApp) {
				out = append(out, tg)
			}
		}
		for _, tg := range items {
			if tg.Kind != string(catalog.TargetKindApp) {
				out = append(out, tg)
			}
		}
	}
	return out
}

func maskKeyPrefix(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	runes := []rune(s)
	switch {
	case len(runes) >= 14:
		n := 8
		if strings.HasPrefix(s, "sk-") || strings.HasPrefix(s, "rk-") {
			n = 10 // at most 7 chars after "sk-"/"rk-", safely below redaction token length
		}
		return string(runes[:n]) + "..."
	case len(runes) >= 8:
		return string(runes[:len(runes)/2]) + "..."
	default:
		return "***"
	}
}

func formatAuthCheckTags(tg engine.TargetStatus) string {
	hasAPIKey := tg.KeyConfigured || (tg.SavedProfile != nil && tg.SavedProfile.HasKey)
	hasOAuth := tg.OAuthConfigured || tg.CredentialState == config.CredOfficialOAuth
	var tags []string
	if hasAPIKey {
		tags = append(tags, "✓ API Key")
	}
	if hasOAuth {
		tags = append(tags, "✓ "+i18n.T("官方登录", "Official Login"))
	}
	return strings.Join(tags, "  ")
}

func formatCitizenAuthSummary(eng *engine.Engine, tg engine.TargetStatus) (ui.StatusKind, string) {
	hasAPIKey := tg.KeyConfigured || (tg.SavedProfile != nil && tg.SavedProfile.HasKey)
	hasOAuth := tg.OAuthConfigured || tg.CredentialState == config.CredOfficialOAuth
	var parts []string
	if hasOAuth {
		parts = append(parts, "✓ "+i18n.T("官方账号", "Official Account"))
	}
	if hasAPIKey {
		label := "✓ API Key"
		if eng != nil {
			if rawKey, ok, _ := eng.ReadSavedAPIKey(tg.TargetID); ok {
				if masked := maskKeyPrefix(rawKey); masked != "" {
					label += " (" + masked + ")"
				}
			}
		}
		parts = append(parts, label)
	}
	if len(parts) == 0 {
		return ui.StatusMuted, i18n.T("未配置", "Not configured")
	}
	return "", strings.Join(parts, "  ·  ")
}

func formatHomeOverviewLines(targets []engine.TargetStatus) []string {
	var ready []engine.TargetStatus
	for _, tg := range targets {
		if tg.CanLaunch {
			ready = append(ready, tg)
		}
	}
	if len(ready) == 0 {
		return nil
	}
	maxName, maxVer := 0, 0
	for _, tg := range ready {
		maxName = max(maxName, ui.DisplayWidth(tg.DisplayName))
		maxVer = max(maxVer, ui.DisplayWidth(formatMenuVersion(tg.Version)))
	}
	lines := make([]string, 0, len(ready))
	for _, tg := range ready {
		namePart := ui.PadRightDisplay(tg.DisplayName, maxName)
		verStr := formatMenuVersion(tg.Version)
		authStr := formatAuthCheckTags(tg)

		line := "✓ " + namePart
		switch {
		case maxVer > 0 && authStr != "":
			line += "  " + ui.PadRightDisplay(verStr, maxVer) + "  ·  " + authStr
		case verStr != "":
			line += "  " + verStr
		case authStr != "":
			line += "  ·  " + authStr
		}
		lines = append(lines, line)
	}
	return lines
}

func printCitizenHomeMenu(ctx context.Context, eng *engine.Engine) []engine.TargetStatus {
	var targets []engine.TargetStatus
	if summary, err := eng.InspectDeviceWithOptions(ctx, engine.InspectOptions{}); err == nil && summary != nil {
		targets = sortTargetsLikeGUI(summary.Targets)
	}
	overview := formatHomeOverviewLines(targets)

	items := make([]ui.MenuItem, 0, len(targets)+1)
	for i, tg := range targets {
		badge, badgeSt := i18n.T("未安装", "Not installed"), ui.StatusMuted
		if tg.CanLaunch {
			badge, badgeSt = i18n.T("已安装", "Installed"), ui.StatusOK
		}
		items = append(items, ui.MenuItem{
			Key:         strconv.Itoa(i + 1),
			Title:       tg.DisplayName,
			Badge:       badge,
			BadgeStatus: badgeSt,
		})
	}
	items = append(items, ui.MenuItem{
		Key:         "0",
		Title:       i18n.T("退出", "Exit"),
		SpaceBefore: true,
		Tier:        ui.MenuTierMuted,
	})
	eng.UI.MenuWithOverview("agent-onboard", formatMenuVersion(eng.Version), overview, items)
	return targets
}

func printCitizenHomeReturnHint(eng *engine.Engine, targets []engine.TargetStatus) {
	parts := make([]string, 0, len(targets)+1)
	for i, tg := range targets {
		parts = append(parts, fmt.Sprintf("%d %s", i+1, tg.DisplayName))
	}
	parts = append(parts, "0 "+i18n.T("退出", "Exit"))
	eng.UI.Info(i18n.Tf(
		"已返回主菜单（%s）。",
		"Returned to main menu (%s).",
		strings.Join(parts, " · "),
	))
}

func runModularMenu(ctx context.Context, eng *engine.Engine) error {
	eng.UI.ClearScreen()
	targets := printCitizenHomeMenu(ctx, eng)

	needRedraw := false
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if needRedraw {
			if eng.UI.CanClearScreen() {
				eng.UI.ClearScreen()
				targets = printCitizenHomeMenu(ctx, eng)
			} else {
				printCitizenHomeReturnHint(eng, targets)
			}
			needRedraw = false
		}
		prompt := i18n.Tf("\n  请选择 [0-%d]: ", "\n  Select [0-%d]: ", len(targets))
		ch, err := eng.UI.PromptKey(prompt, allowedDigits(len(targets))+"q", false)
		if err != nil {
			return normalizeMenuExitErr(err)
		}
		if ch == 0 {
			eng.UI.Info(i18n.T("多次输入无效，已退出。", "Too many invalid inputs; exiting."))
			return nil
		}
		if ch == '0' || ch == 'q' {
			eng.UI.Info(i18n.T("已退出。", "Exited."))
			return nil
		}

		idx := int(ch - '0')
		if idx < 1 || idx > len(targets) {
			continue
		}
		readErr, opErr := runCitizenMenu(ctx, eng, targets[idx-1].TargetID, targets[idx-1].DisplayName)
		if readErr != nil {
			return normalizeMenuExitErr(readErr)
		}
		if opErr != nil {
			eng.UI.RenderError(opErr)
			if eng.UI.CanClearScreen() {
				if pErr := waitReturnToMain(eng.UI); pErr != nil {
					return normalizeMenuExitErr(pErr)
				}
			}
		}
		needRedraw = true
	}
}

func waitContinueInCitizen(p *ui.Printer) error {
	_, err := p.PromptKey(
		i18n.T("\n  按回车或 [0] 继续...", "\n  Press Enter or [0] to continue..."),
		"0",
		true,
	)
	return err
}

func findTargetInSummary(summary *engine.DeviceSummary, targetID string) (engine.TargetStatus, bool) {
	if summary == nil {
		return engine.TargetStatus{}, false
	}
	for _, tg := range summary.Targets {
		if tg.TargetID == targetID {
			return tg, true
		}
	}
	return engine.TargetStatus{}, false
}

func inspectCitizenWithUpdates(ctx context.Context, eng *engine.Engine, targetID string) (*engine.DeviceSummary, engine.TargetStatus, bool, error) {
	summary, err := eng.InspectDeviceWithOptions(ctx, engine.InspectOptions{})
	if err != nil || summary == nil {
		return nil, engine.TargetStatus{}, false, err
	}
	tg, ok := findTargetInSummary(summary, targetID)
	if !ok {
		return summary, engine.TargetStatus{}, false, nil
	}

	subset := make(map[string]inspect.ComponentStatus)
	addComp := func(id string) {
		if c, exists := summary.Components[id]; exists && c.Installed && c.DynamicRemote {
			subset[id] = c
		}
	}
	addComp(tg.TargetID)
	for _, d := range tg.RequiredDeps {
		addComp(d.ID)
	}
	for _, d := range tg.RecommendedDeps {
		addComp(d.ID)
	}
	if len(subset) > 0 {
		updates := eng.CheckComponentUpdatesOnly(ctx, subset, "")
		inspect.ApplyComponentUpdates(summary, updates)
		tg, _ = findTargetInSummary(summary, targetID)
	}
	return summary, tg, true, nil
}

func formatVersionArrow(cur, latest string) string {
	c := formatMenuVersion(cur)
	if c == "" {
		c = i18n.T("已安装", "installed")
	}
	l := formatMenuVersion(latest)
	if l == "" {
		return c
	}
	return c + " → " + l
}

func overviewRowIcon(st ui.StatusKind) string {
	switch st {
	case ui.StatusOK:
		return "✓"
	case ui.StatusWarn:
		return "⚠"
	case ui.StatusFail:
		return "✗"
	case ui.StatusMuted:
		return "○"
	default:
		return ""
	}
}

func formatCitizenOverviewLines(eng *engine.Engine, summary *engine.DeviceSummary, tg engine.TargetStatus) []string {
	rows := buildCitizenOverviewRows(eng, summary, tg)
	maxLabel := 0
	for _, r := range rows {
		maxLabel = max(maxLabel, ui.DisplayWidth(r.Label))
	}
	lines := make([]string, 0, len(rows))
	for _, r := range rows {
		label := ui.PadRightDisplay(r.Label, maxLabel)
		val := r.Value
		if icon := overviewRowIcon(r.Status); icon != "" {
			val = icon + " " + val
		}
		if r.Subtext != "" {
			val += "  " + r.Subtext
		}
		lines = append(lines, label+"  "+val)
	}
	return lines
}

func buildCitizenOverviewRows(eng *engine.Engine, summary *engine.DeviceSummary, tg engine.TargetStatus) []ui.CardRow {
	var rows []ui.CardRow

	mainRow := ui.CardRow{Label: i18n.T("主程序", "Client")}
	mainComp := summary.Components[tg.TargetID]
	switch {
	case !tg.Installed:
		mainRow.Status = ui.StatusMuted
		mainRow.Value = i18n.T("未安装", "Not installed")
	case !tg.CanLaunch:
		mainRow.Status = ui.StatusWarn
		mainRow.Value = formatMenuVersion(tg.Version)
		if mainRow.Value == "" {
			mainRow.Value = i18n.T("已安装", "Installed")
		}
		mainRow.Subtext = i18n.T("缺必装依赖", "Missing required dependency")
	case tg.UpdateAvailable:
		mainRow.Status = ui.StatusWarn
		mainRow.Value = formatVersionArrow(tg.Version, tg.LatestVersion)
		if !tg.Managed && mainComp.Driver == string(catalog.DriverNpm) {
			mainRow.Subtext = i18n.T("外部安装，可切换托管版", "External install; switchable to managed")
		} else if !tg.Managed && mainComp.Driver != string(catalog.DriverMSStore) {
			mainRow.Subtext = i18n.T("请通过原安装方式更新", "Update via original install method")
		} else {
			mainRow.Subtext = i18n.T("可更新", "Update available")
		}
	default:
		mainRow.Status = ui.StatusOK
		mainRow.Value = formatMenuVersion(tg.Version)
		if mainRow.Value == "" {
			mainRow.Value = i18n.T("已安装", "Installed")
		}
		if tg.ConfirmedLatest {
			mainRow.Subtext = i18n.T("已是最新", "Up to date")
		} else if mainComp.UpdateFailed {
			mainRow.Subtext = i18n.T("未能检查更新", "Could not check for updates")
		}
	}
	rows = append(rows, mainRow)

	if len(tg.RequiredDeps) > 0 {
		parts := make([]string, 0, len(tg.RequiredDeps))
		st := ui.StatusOK
		for _, d := range tg.RequiredDeps {
			switch {
			case !d.Installed:
				st = ui.StatusMuted
				if d.MinVersion != "" {
					parts = append(parts, i18n.Tf("%s 未安装（需 ≥%s）", "%s not installed (requires ≥%s)", d.Name, d.MinVersion))
				} else {
					parts = append(parts, i18n.Tf("%s 未安装", "%s not installed", d.Name))
				}
			case !d.MeetsMin:
				st = ui.StatusWarn
				parts = append(parts, i18n.Tf("%s %s（需 ≥%s）", "%s %s (requires ≥%s)", d.Name, formatMenuVersion(d.Version), d.MinVersion))
			case d.UpdateAvailable && d.Managed:
				if st == ui.StatusOK {
					st = ui.StatusWarn
				}
				parts = append(parts, d.Name+" "+formatVersionArrow(d.Version, d.LatestVersion))
			case summary.Components[d.ID].UpdateFailed:
				if st == ui.StatusOK {
					st = ui.StatusWarn
				}
				label := d.Name
				if ver := formatMenuVersion(d.Version); ver != "" {
					label += " " + ver
				}
				parts = append(parts, label+i18n.T("（未能检查更新）", " (check failed)"))
			default:
				ver := formatMenuVersion(d.Version)
				if ver != "" {
					parts = append(parts, d.Name+" "+ver)
				} else {
					parts = append(parts, d.Name)
				}
			}
		}
		rows = append(rows, ui.CardRow{
			Label:  i18n.T("必装依赖", "Required"),
			Status: st,
			Value:  strings.Join(parts, "  ·  "),
		})
	}

	authSt, authVal := formatCitizenAuthSummary(eng, tg)
	rows = append(rows, ui.CardRow{
		Label:  i18n.T("登录认证", "Login & Auth"),
		Status: authSt,
		Value:  authVal,
	})

	if len(tg.RecommendedDeps) > 0 {
		parts := make([]string, 0, len(tg.RecommendedDeps))
		for _, d := range tg.RecommendedDeps {
			switch {
			case !d.Installed:
				parts = append(parts, i18n.Tf("%s 未装", "%s not installed", d.Name))
			case d.UpdateAvailable:
				parts = append(parts, "⚠ "+d.Name+" "+formatVersionArrow(d.Version, d.LatestVersion))
			case summary.Components[d.ID].UpdateFailed:
				parts = append(parts, "⚠ "+d.Name+i18n.T("（未能检查更新）", " (check failed)"))
			default:
				parts = append(parts, "✓ "+d.Name)
			}
		}
		rows = append(rows, ui.CardRow{
			Label: i18n.T("推荐依赖", "Recommended"),
			Value: strings.Join(parts, "  ·  "),
		})
	}

	return rows
}

type citizenPrimaryMode int

const (
	primaryInstall citizenPrimaryMode = iota
	primaryUpdate
	primaryManualOnly
	primaryCheckFailed
	primaryUpToDate
)

type citizenPrimaryAction struct {
	mode           citizenPrimaryMode
	item           ui.MenuItem
	installMain    bool
	installDepIDs  []string
	autoUpdateIDs  []string
	externalNpmIDs []string
	manualNotices  []string
}

func evaluateCitizenPrimary(summary *engine.DeviceSummary, tg engine.TargetStatus) citizenPrimaryAction {
	act := citizenPrimaryAction{item: ui.MenuItem{Key: "1"}}

	if !tg.CanLaunch {
		var missingDepIDs, missingDepNames, manualBelowMin []string
		for _, d := range tg.RequiredDeps {
			if !d.Installed {
				missingDepIDs = append(missingDepIDs, d.ID)
				missingDepNames = append(missingDepNames, d.Name)
			} else if !d.MeetsMin {
				if d.Managed {
					missingDepIDs = append(missingDepIDs, d.ID)
					missingDepNames = append(missingDepNames, d.Name)
				} else {
					manualBelowMin = append(manualBelowMin, i18n.Tf(
						"已检测到外部 %s %s，低于 %s 要求的最低版本 %s，请先通过原方式升级。",
						"External %s %s is below the minimum %s required by %s; please upgrade it via its original method.",
						d.Name, formatMenuVersion(d.Version), tg.DisplayName, d.MinVersion,
					))
				}
			}
		}
		if tg.Installed && len(missingDepIDs) == 0 && len(manualBelowMin) > 0 {
			act.mode = primaryManualOnly
			act.manualNotices = manualBelowMin
			act.item.Title = i18n.T("一键安装", "One-Click Install")
			act.item.Badge = i18n.T("需升级依赖", "Upgrade dep")
			act.item.BadgeStatus = ui.StatusWarn
			act.item.Tier = ui.MenuTierMuted
			act.item.Desc = i18n.T("外部必装依赖版本过低，请先通过原方式升级", "External required dependency is below minimum version")
			return act
		}
		act.mode = primaryInstall
		act.installMain = !tg.Installed
		act.installDepIDs = missingDepIDs
		act.manualNotices = manualBelowMin
		act.item.Title = i18n.T("一键安装", "One-Click Install")
		act.item.Tier = ui.MenuTierPrimary
		switch {
		case !tg.Installed && len(missingDepNames) > 0:
			act.item.Desc = i18n.Tf("安装 %s 并补齐 %s", "Install %s and %s", tg.DisplayName, strings.Join(missingDepNames, i18n.T("、", ", ")))
		case !tg.Installed:
			act.item.Desc = i18n.Tf("安装 %s", "Install %s", tg.DisplayName)
		default:
			act.item.Desc = i18n.Tf("补齐必装依赖：%s", "Install required dependencies: %s", strings.Join(missingDepNames, i18n.T("、", ", ")))
		}
		return act
	}

	var updateLabels []string
	checkFailed := false
	checkUpdatable := func(id, name string, installed, managed, updateAvail bool, curVer, latestVer string) {
		c := summary.Components[id]
		if !installed {
			return
		}
		if c.UpdateFailed {
			checkFailed = true
			return
		}
		if !updateAvail {
			return
		}
		switch {
		case managed || c.Driver == string(catalog.DriverMSStore):
			act.autoUpdateIDs = append(act.autoUpdateIDs, id)
			updateLabels = append(updateLabels, name+" "+formatVersionArrow(curVer, latestVer))
		case c.Driver == string(catalog.DriverNpm):
			act.externalNpmIDs = append(act.externalNpmIDs, id)
			updateLabels = append(updateLabels, name+" "+formatVersionArrow(curVer, latestVer))
		default:
			act.manualNotices = append(act.manualNotices, i18n.Tf(
				"%s 有新版 %s，请通过原安装方式更新。",
				"%s %s is available. Update it using the original installation method.",
				name, formatMenuVersion(latestVer),
			))
		}
	}
	for _, d := range tg.RequiredDeps {
		checkUpdatable(d.ID, d.Name, d.Installed, d.Managed, d.UpdateAvailable, d.Version, d.LatestVersion)
	}
	checkUpdatable(tg.TargetID, tg.DisplayName, tg.Installed, tg.Managed, tg.UpdateAvailable, tg.Version, tg.LatestVersion)

	if len(act.autoUpdateIDs) > 0 || len(act.externalNpmIDs) > 0 {
		act.mode = primaryUpdate
		act.item.Title = i18n.T("一键更新", "One-Click Update")
		act.item.Badge = i18n.T("可更新", "Update")
		act.item.BadgeStatus = ui.StatusWarn
		act.item.Tier = ui.MenuTierPrimary
		act.item.Desc = strings.Join(updateLabels, "  ·  ")
		return act
	}
	if len(act.manualNotices) > 0 {
		act.mode = primaryManualOnly
		act.item.Title = i18n.T("一键更新", "One-Click Update")
		act.item.Badge = i18n.T("需手动更新", "Manual update")
		act.item.BadgeStatus = ui.StatusWarn
		act.item.Tier = ui.MenuTierMuted
		act.item.Desc = i18n.T("外部安装组件有新版，请通过原方式更新", "External component has an update; update via original method")
		return act
	}

	if checkFailed {
		act.mode = primaryCheckFailed
		act.item.Title = i18n.T("一键安装", "One-Click Install")
		act.item.Badge = i18n.T("未能检查更新", "Check failed")
		act.item.BadgeStatus = ui.StatusWarn
		act.item.Tier = ui.MenuTierMuted
		act.item.Desc = i18n.T("已安装，但未能获取最新版本信息", "Installed, but could not check for updates")
		return act
	}

	act.mode = primaryUpToDate
	act.item.Title = i18n.T("一键安装", "One-Click Install")
	act.item.Tier = ui.MenuTierMuted
	act.item.Badge = i18n.T("已最新", "Up to date")
	return act
}

type citizenRecMode int

const (
	recInstall citizenRecMode = iota
	recUpdate
	recManualOnly
	recCheckFailed
	recUpToDate
)

type citizenRecAction struct {
	visible       bool
	mode          citizenRecMode
	item          ui.MenuItem
	targetIDs     []string
	manualNotices []string
}

func evaluateCitizenRec(summary *engine.DeviceSummary, tg engine.TargetStatus) citizenRecAction {
	if len(tg.RecommendedDeps) == 0 {
		return citizenRecAction{}
	}
	act := citizenRecAction{visible: true, item: ui.MenuItem{Key: "2"}}
	var missingIDs, missingNames []string
	var updateIDs, updateLabels, manualNotices []string
	checkFailed := false
	for _, d := range tg.RecommendedDeps {
		if !d.Installed {
			missingIDs = append(missingIDs, d.ID)
			missingNames = append(missingNames, d.Name)
			continue
		}
		c := summary.Components[d.ID]
		if c.UpdateFailed {
			checkFailed = true
			continue
		}
		if !d.UpdateAvailable {
			continue
		}
		if d.Managed || c.Driver == string(catalog.DriverMSStore) {
			updateIDs = append(updateIDs, d.ID)
			updateLabels = append(updateLabels, d.Name+" "+formatVersionArrow(d.Version, d.LatestVersion))
		} else {
			manualNotices = append(manualNotices, i18n.Tf(
				"%s 有新版 %s，请通过原安装方式更新。",
				"%s %s is available. Update it using the original installation method.",
				d.Name, formatMenuVersion(d.LatestVersion),
			))
		}
	}

	if len(missingIDs) > 0 {
		act.mode = recInstall
		act.targetIDs = missingIDs
		act.item.Title = i18n.T("安装推荐依赖", "Install Recommended Deps")
		act.item.Desc = i18n.Tf("补装 %s", "Install %s", strings.Join(missingNames, i18n.T("、", ", ")))
		return act
	}
	if len(updateIDs) > 0 {
		act.mode = recUpdate
		act.targetIDs = updateIDs
		act.manualNotices = manualNotices
		act.item.Title = i18n.T("更新推荐依赖", "Update Recommended Deps")
		act.item.Badge = i18n.T("可更新", "Update")
		act.item.BadgeStatus = ui.StatusWarn
		act.item.Desc = strings.Join(updateLabels, "  ·  ")
		return act
	}
	if len(manualNotices) > 0 {
		act.mode = recManualOnly
		act.manualNotices = manualNotices
		act.item.Title = i18n.T("更新推荐依赖", "Update Recommended Deps")
		act.item.Badge = i18n.T("需手动更新", "Manual update")
		act.item.BadgeStatus = ui.StatusWarn
		act.item.Tier = ui.MenuTierMuted
		act.item.Desc = i18n.T("外部推荐依赖有新版，请通过原方式更新", "External recommended deps have updates; update via original method")
		return act
	}

	if checkFailed {
		act.mode = recCheckFailed
		act.item.Title = i18n.T("安装推荐依赖", "Install Recommended Deps")
		act.item.Badge = i18n.T("未能检查更新", "Check failed")
		act.item.BadgeStatus = ui.StatusWarn
		act.item.Tier = ui.MenuTierMuted
		act.item.Desc = i18n.T("已安装，但未能获取最新版本信息", "Installed, but could not check for updates")
		return act
	}

	act.mode = recUpToDate
	act.item.Title = i18n.T("安装推荐依赖", "Install Recommended Deps")
	act.item.Badge = i18n.T("已最新", "Up to date")
	act.item.Tier = ui.MenuTierMuted
	return act
}

func execCitizenPrimary(ctx context.Context, eng *engine.Engine, summary *engine.DeviceSummary, tg engine.TargetStatus, act citizenPrimaryAction) (readErr error, opErr error) {
	switch act.mode {
	case primaryUpToDate:
		eng.UI.OK(i18n.T("主程序及必装依赖均已是最新版本。", "Client and required dependencies are already up to date."))
		return nil, nil
	case primaryCheckFailed:
		eng.UI.Warn(i18n.T("主程序或必装依赖未能检查更新，请检查网络或代理后重试。", "Could not check for updates for the client or required dependencies. Check your network/proxy and try again."))
		return nil, nil
	case primaryManualOnly:
		for _, msg := range act.manualNotices {
			eng.UI.Warn(msg)
		}
		return nil, nil
	case primaryInstall:
		if act.installMain {
			res, err := eng.RunInstallWithDependencies(ctx, tg.TargetID)
			renderInstallResults(eng, res)
			if err == nil {
				printPostInstallHint(eng, tg.TargetID)
			}
			return nil, err
		}
		if len(act.installDepIDs) > 0 {
			res, err := eng.RunInstallComponents(ctx, act.installDepIDs)
			renderInstallResults(eng, res)
			if err == nil {
				printPostInstallHint(eng, tg.TargetID)
			}
			return nil, err
		}
		return nil, nil
	case primaryUpdate:
		var firstErr error
		if len(act.autoUpdateIDs) > 0 {
			res, err := eng.RunInstallComponents(ctx, act.autoUpdateIDs)
			renderInstallResults(eng, res)
			if err != nil {
				firstErr = err
			}
		}
		for _, id := range act.externalNpmIDs {
			c := summary.Components[id]
			ok, confirmErr := eng.UI.Confirm(i18n.Tf(
				"%s 无法确认可原地更新。是否保留原版并另装托管版后切换？(y/N): ",
				"%s cannot be confirmed for in-place updating. Keep the original and install a managed copy, then switch? (y/N): ",
				c.Name,
			))
			if confirmErr != nil {
				return confirmErr, firstErr
			}
			if !ok {
				continue
			}
			res, err := eng.RunInstallExternalTakeover(ctx, id, c.Location, c.Version)
			renderInstallResults(eng, res)
			if err == nil {
				printPostInstallHint(eng, id)
			} else if firstErr == nil {
				firstErr = err
			}
		}
		for _, msg := range act.manualNotices {
			eng.UI.Warn(msg)
		}
		return nil, firstErr
	}
	return nil, nil
}

func execCitizenRec(ctx context.Context, eng *engine.Engine, tg engine.TargetStatus, act citizenRecAction) error {
	switch act.mode {
	case recUpToDate:
		eng.UI.OK(i18n.T("所有推荐依赖均已安装且为最新版本。", "All recommended dependencies are already installed and up to date."))
		return nil
	case recCheckFailed:
		eng.UI.Warn(i18n.T("推荐依赖未能检查更新，请检查网络或代理后重试。", "Could not check for updates for recommended dependencies. Check your network/proxy and try again."))
		return nil
	case recManualOnly:
		for _, msg := range act.manualNotices {
			eng.UI.Warn(msg)
		}
		return nil
	case recInstall, recUpdate:
		res, err := eng.RunInstallComponents(ctx, act.targetIDs)
		renderInstallResults(eng, res)
		if err == nil && tg.TargetID == catalog.ComponentClaudeCLI {
			for _, id := range act.targetIDs {
				if id == catalog.ComponentGit {
					printClaudePortableGitBashHintIfNeeded(eng)
					break
				}
			}
		}
		for _, msg := range act.manualNotices {
			eng.UI.Warn(msg)
		}
		return err
	}
	return nil
}

type citizenMenuActionKind int

const (
	citizenActPrimary citizenMenuActionKind = iota
	citizenActRec
	citizenActUninstall
	citizenActAccount
)

type citizenMenuEntry struct {
	kind citizenMenuActionKind
	item ui.MenuItem
}

func buildCitizenMenuEntries(tg engine.TargetStatus, primary citizenPrimaryAction, rec citizenRecAction) []citizenMenuEntry {
	entries := []citizenMenuEntry{{kind: citizenActPrimary, item: primary.item}}
	if rec.visible {
		entries = append(entries, citizenMenuEntry{kind: citizenActRec, item: rec.item})
	}

	uninstallItem := ui.MenuItem{
		Title: i18n.T("卸载", "Uninstall"),
		Desc:  i18n.Tf("仅移除 %s，保留依赖与配置", "Remove %s only; keep deps and configs", tg.DisplayName),
	}
	if !tg.Installed {
		uninstallItem.Desc = ""
		uninstallItem.Badge = i18n.T("未安装", "Not installed")
		uninstallItem.Tier = ui.MenuTierMuted
	}
	entries = append(entries, citizenMenuEntry{kind: citizenActUninstall, item: uninstallItem})

	entries = append(entries, citizenMenuEntry{
		kind: citizenActAccount,
		item: ui.MenuItem{
			Title:       i18n.T("登录认证", "Login & Auth"),
			Desc:        i18n.T("官方账号 / 第三方 API Key / 检测连通", "Official Account / Third-Party API Key / Test Connection"),
			SpaceBefore: true,
		},
	})

	for i := range entries {
		entries[i].item.Key = strconv.Itoa(i + 1)
	}
	return entries
}

func execCitizenUninstall(ctx context.Context, eng *engine.Engine, summary *engine.DeviceSummary, tg engine.TargetStatus) error {
	if !tg.Installed {
		eng.UI.Info(i18n.Tf("%s 尚未安装，无需卸载。", "%s is not installed.", tg.DisplayName))
		return nil
	}
	opts := engine.UninstallOptions{Target: tg.TargetID}
	if comp, ok := summary.Components[tg.TargetID]; ok {
		expected := engine.ComponentStatusProbe(comp)
		opts.Expected = &expected
	}
	return eng.RunUninstall(ctx, opts)
}

func formatAccountOverviewLines(eng *engine.Engine, tg engine.TargetStatus) []string {
	hasVaultKey := tg.SavedProfile != nil && tg.SavedProfile.HasKey
	var keyPrefix string
	if eng != nil {
		if rawKey, ok, _ := eng.ReadSavedAPIKey(tg.TargetID); ok {
			keyPrefix = maskKeyPrefix(rawKey)
		}
	}
	var rows []ui.CardRow

	activeRow := ui.CardRow{Label: i18n.T("当前生效", "Active")}
	switch tg.CredentialState {
	case config.CredOfficialOAuth:
		activeRow.Status = ui.StatusOK
		activeRow.Value = i18n.T("官方账号", "Official Account")
		if hasVaultKey {
			if keyPrefix != "" {
				activeRow.Subtext = i18n.Tf("保险箱已存 API Key (%s)", "Vaulted API Key (%s)", keyPrefix)
			} else {
				activeRow.Subtext = i18n.T("保险箱已存 API Key", "API Key saved in vault")
			}
		}
	case config.CredAPIKey:
		activeRow.Status = ui.StatusOK
		activeRow.Value = i18n.T("第三方 API Key", "Third-Party API Key")
		if keyPrefix != "" {
			activeRow.Value += " (" + keyPrefix + ")"
		}
		if tg.OAuthConfigured {
			activeRow.Subtext = i18n.T("本地已有官方账号", "Local official account available")
		} else if strings.TrimSpace(tg.Model) != "" {
			activeRow.Subtext = tg.Model
		}
	case config.CredConflict:
		activeRow.Status = ui.StatusWarn
		activeRow.Value = i18n.T("认证冲突", "Auth conflict")
		activeRow.Subtext = strings.TrimSpace(tg.ConflictReason)
	default:
		activeRow.Status = ui.StatusMuted
		activeRow.Value = i18n.T("未配置", "Not configured")
		if hasVaultKey {
			if keyPrefix != "" {
				activeRow.Subtext = i18n.Tf("保险箱已存 API Key (%s)", "Vaulted API Key (%s)", keyPrefix)
			} else {
				activeRow.Subtext = i18n.T("保险箱已存 API Key", "API Key saved in vault")
			}
		}
	}
	rows = append(rows, activeRow)

	if tg.SharedAuthNote {
		sharedNote := i18n.T("Codex App 与 Codex CLI 共用 ~/.codex", "Codex App and Codex CLI share ~/.codex")
		if tg.AuthScope == catalog.AuthScopeAntigravityCLI {
			sharedNote = i18n.T(
				"Antigravity CLI 与桌面端/IDE 共用 ~/.gemini/config/config.json（需 agy >= 1.2.15；桌面端需重启生效）",
				"Antigravity CLI and Desktop/IDE share ~/.gemini/config/config.json (requires agy >= 1.2.15; restart Desktop to apply)",
			)
		}
		rows = append(rows, ui.CardRow{
			Label: i18n.T("配置共用", "Shared"),
			Value: sharedNote,
		})
	}

	maxLabel := 0
	for _, r := range rows {
		maxLabel = max(maxLabel, ui.DisplayWidth(r.Label))
	}
	lines := make([]string, 0, len(rows))
	for _, r := range rows {
		label := ui.PadRightDisplay(r.Label, maxLabel)
		val := r.Value
		if icon := overviewRowIcon(r.Status); icon != "" {
			val = icon + " " + val
		}
		if r.Subtext != "" {
			val += "  " + r.Subtext
		}
		lines = append(lines, label+"  "+val)
	}
	return lines
}

func runCitizenAPIKeyAction(ctx context.Context, eng *engine.Engine, adapter agent.Adapter, tg engine.TargetStatus) (acted bool, readErr error, err error) {
	hasVaultKey := tg.SavedProfile != nil && tg.SavedProfile.HasKey
	if hasVaultKey && tg.CredentialState != config.CredAPIKey {
		items := []ui.MenuItem{
			{Key: "1", Title: i18n.T("秒切回保险箱已存 API Key", "Switch back to vaulted API Key"), Desc: i18n.T("推荐，免重填直接切回第三方 API Key", "Recommended; switch back without re-entering credentials"), Tier: ui.MenuTierPrimary},
			{Key: "2", Title: i18n.T("重新配置 BaseURL 与 Key", "Configure new Base URL & Key"), Desc: i18n.T("离线原样安全写入（不发网络请求）", "Offline verbatim save (no network requests)")},
			{Key: "3", Title: i18n.T("自行配置（查看路径）", "Manual Setup (Show Paths)"), Desc: i18n.T("仅展示配置文件所在路径，不做任何写入", "Show config file paths only without writing anything")},
			{Key: "0", Title: i18n.T("返回上一级", "Back"), SpaceBefore: true, Tier: ui.MenuTierMuted},
		}
		eng.UI.ClearScreen()
		eng.UI.MenuWithOverview("← "+tg.DisplayName+" · "+i18n.T("第三方 API Key", "Third-Party API Key"), "", nil, items)
		mode, rErr := promptNumberChoice(eng.UI, i18n.T("\n  请选择 [0-3]: ", "\n  Select [0-3]: "), 3)
		if rErr != nil {
			return false, rErr, nil
		}
		switch mode {
		case 1:
			res, aErr := eng.ActivateSavedAPIKey(ctx, tg.TargetID)
			if aErr != nil {
				return true, nil, aErr
			}
			if res != nil {
				for _, warn := range res.Warnings {
					if trimmed := strings.TrimSpace(warn); trimmed != "" {
						eng.UI.Warn(trimmed)
					}
				}
				eng.UI.OK(i18n.Tf("已切回 %s 的第三方 API Key 配置。", "Switched %s back to third-party API Key.", tg.DisplayName))
				printPostConfigureHintIfNeeded(eng, tg.TargetID)
			}
			return true, nil, nil
		case 2:
			cErr := eng.RunConfigure(ctx, engine.ConfigureOptions{Agent: tg.TargetID})
			if cErr == nil {
				printPostConfigureHintIfNeeded(eng, tg.TargetID)
			}
			return true, nil, cErr
		case 3:
			PrintManualConfigPaths(eng, adapter)
			return true, nil, nil
		default:
			return false, nil, nil
		}
	}
	return runConfigureForAdapter(ctx, eng, adapter)
}

func runCitizenVerifyAction(ctx context.Context, eng *engine.Engine, tg engine.TargetStatus) (acted bool, readErr error, err error) {
	eng.UI.ClearScreen()
	if tg.KeyConfigured || tg.Configured {
		items := []ui.MenuItem{
			{Key: "1", Title: i18n.T("检测当前已保存配置", "Test Saved Config"), Desc: i18n.T("纯内存探测本地配置的连通性与可用模型", "In-memory check of saved endpoint and models")},
			{Key: "2", Title: i18n.T("检测临时 URL + Key", "Test Temporary URL + Key"), Desc: i18n.T("纯内存临时检测，不改动本地配置", "In-memory test without changing local config")},
			{Key: "0", Title: i18n.T("返回上一级", "Back"), SpaceBefore: true, Tier: ui.MenuTierMuted},
		}
		eng.UI.MenuWithOverview("← "+tg.DisplayName+" · "+i18n.T("检测连通", "Test Connection"), "", nil, items)
		choice, rErr := promptNumberChoice(eng.UI, i18n.T("\n  请选择 [0-2]: ", "\n  Select [0-2]: "), 2)
		if rErr != nil || choice == 0 {
			return false, rErr, nil
		}
		if choice == 1 {
			return true, nil, eng.RunVerifyWithOptions(ctx, engine.VerifyOptions{Agent: tg.TargetID})
		}
		eng.UI.ClearScreen()
	}
	return runTempVerifyForTarget(ctx, eng, tg.TargetID)
}

func runCitizenAccountMenu(ctx context.Context, eng *engine.Engine, targetID, fallbackName string) (readErr error, opErr error) {
	adapter, ok := menuRegistry(eng).Get(targetID)
	if !ok {
		return nil, errors.New(i18n.Tf("未找到助手适配器：%s", "assistant adapter not found: %s", targetID))
	}
	for {
		if ctx.Err() != nil {
			return ctx.Err(), nil
		}
		summary, err := eng.InspectDeviceWithOptions(ctx, engine.InspectOptions{})
		if err != nil {
			return nil, err
		}
		tg, found := findTargetInSummary(summary, targetID)
		if !found {
			return nil, errors.New(i18n.Tf("未找到目标组件：%s", "target component not found: %s", targetID))
		}
		fallbackName = tg.DisplayName

		hasVaultKey := tg.SavedProfile != nil && tg.SavedProfile.HasKey
		oauthDesc := i18n.T("清理第三方冲突并登录官方账号", "Clear third-party conflicts and sign in officially")
		if tg.CredentialState == config.CredOfficialOAuth {
			oauthDesc = i18n.T("已登录 · 重新登录或切换官方账号", "Signed in · Re-login or switch official account")
		} else if tg.OAuthConfigured {
			oauthDesc = i18n.T("秒切回本地官方账号 / 重新登录", "Switch back to local official session / re-login")
		}
		apiKeyDesc := i18n.T("离线写入 BaseURL 与 Key / 查看配置路径", "Offline Base URL & Key setup / config paths")
		if hasVaultKey && tg.CredentialState != config.CredAPIKey {
			apiKeyDesc = i18n.T("秒切回保险箱 Key / 重新配置 / 查看路径", "Switch back to vaulted Key / reconfigure / paths")
		}

		items := []ui.MenuItem{
			{Key: "1", Title: i18n.T("官方账号", "Official Account"), Desc: oauthDesc},
			{Key: "2", Title: i18n.T("第三方 API Key", "Third-Party API Key"), Desc: apiKeyDesc},
			{Key: "3", Title: i18n.T("检测连通", "Test Connection"), Desc: i18n.T("纯内存测当前配置或临时 Key（不改配置）", "In-memory test of saved or temporary URL + Key")},
			{Key: "0", Title: i18n.T("返回上一级", "Back"), SpaceBefore: true, Tier: ui.MenuTierMuted},
		}

		eng.UI.ClearScreen()
		eng.UI.MenuWithOverview("← "+fallbackName+" · "+i18n.T("登录认证", "Login & Auth"), "", formatAccountOverviewLines(eng, tg), items)

		choice, rErr := promptNumberChoice(eng.UI, i18n.T("\n  请选择 [0-3]: ", "\n  Select [0-3]: "), 3)
		if rErr != nil {
			return rErr, nil
		}
		if choice == 0 {
			return nil, nil
		}

		var (
			acted       bool
			execReadErr error
			execErr     error
		)
		switch choice {
		case 1:
			eng.UI.ClearScreen()
			acted, execReadErr, execErr = runOfficialLoginForAdapter(ctx, eng, adapter)
		case 2:
			acted, execReadErr, execErr = runCitizenAPIKeyAction(ctx, eng, adapter, tg)
		case 3:
			acted, execReadErr, execErr = runCitizenVerifyAction(ctx, eng, tg)
		}
		if execReadErr != nil {
			return execReadErr, nil
		}
		if execErr != nil {
			eng.UI.RenderError(execErr)
			acted = true
		}
		if acted && eng.UI.CanClearScreen() {
			if pErr := waitContinueInCitizen(eng.UI); pErr != nil {
				return pErr, nil
			}
		}
	}
}

func runCitizenMenu(ctx context.Context, eng *engine.Engine, targetID, fallbackName string) (readErr error, opErr error) {
	for {
		if ctx.Err() != nil {
			return ctx.Err(), nil
		}
		eng.UI.ClearScreen()
		eng.UI.Muted(i18n.Tf("正在读取 %s 状态与更新...", "Checking %s status and updates...", fallbackName))
		summary, tg, found, err := inspectCitizenWithUpdates(ctx, eng, targetID)
		if err != nil {
			eng.UI.ClearScreen()
			return nil, err
		}
		if !found {
			eng.UI.ClearScreen()
			return nil, errors.New(i18n.Tf("未找到目标组件：%s", "target component not found: %s", targetID))
		}
		fallbackName = tg.DisplayName

		primary := evaluateCitizenPrimary(summary, tg)
		rec := evaluateCitizenRec(summary, tg)
		entries := buildCitizenMenuEntries(tg, primary, rec)

		items := make([]ui.MenuItem, 0, len(entries)+1)
		for _, e := range entries {
			items = append(items, e.item)
		}
		items = append(items, ui.MenuItem{
			Key:         "0",
			Title:       i18n.T("返回主菜单", "Back to Main Menu"),
			SpaceBefore: true,
			Tier:        ui.MenuTierMuted,
		})

		eng.UI.ClearScreen()
		eng.UI.MenuWithOverview("← "+tg.DisplayName, "", formatCitizenOverviewLines(eng, summary, tg), items)

		choice, rErr := promptNumberChoice(eng.UI, i18n.Tf("\n  请选择 [0-%d]: ", "\n  Select [0-%d]: ", len(entries)), len(entries))
		if rErr != nil {
			return rErr, nil
		}
		if choice == 0 {
			return nil, nil
		}

		var (
			needPause   = true
			execReadErr error
			execErr     error
		)
		switch entries[choice-1].kind {
		case citizenActPrimary:
			execReadErr, execErr = execCitizenPrimary(ctx, eng, summary, tg, primary)
		case citizenActRec:
			execErr = execCitizenRec(ctx, eng, tg, rec)
		case citizenActUninstall:
			execErr = execCitizenUninstall(ctx, eng, summary, tg)
		case citizenActAccount:
			needPause = false
			execReadErr, execErr = runCitizenAccountMenu(ctx, eng, tg.TargetID, tg.DisplayName)
		}
		if execReadErr != nil {
			return execReadErr, nil
		}
		if execErr != nil {
			eng.UI.RenderError(execErr)
			needPause = true
		}
		if needPause && eng.UI.CanClearScreen() {
			if pErr := waitContinueInCitizen(eng.UI); pErr != nil {
				return pErr, nil
			}
		}
	}
}

func runMenuInstall(ctx context.Context, eng *engine.Engine) (acted bool, readErr error, err error) {
	eng.UI.ClearScreen()
	eng.UI.Muted(i18n.T("正在读取组件状态...", "Checking component status..."))
	summary, sErr := eng.InspectDeviceWithOptions(ctx, engine.InspectOptions{ComponentsOnly: true})
	var components []engine.InstallComponentInfo
	var items []ui.MenuItem

	if sErr == nil && summary != nil && len(summary.Targets) > 0 {
		rich := eng.UI.RichStyle()
		for idx, tg := range summary.Targets {
			components = append(components, engine.InstallComponentInfo{
				ID: tg.TargetID, Kind: tg.Kind, TargetID: tg.TargetID, DisplayName: tg.DisplayName,
				Installed: tg.Installed, Managed: tg.Managed, Version: tg.Version, Location: tg.Location,
			})
			badge, badgeSt := targetMenuBadge(tg)
			items = append(items, ui.MenuItem{
				Key: strconv.Itoa(idx + 1), Title: tg.DisplayName,
				Desc: inspect.FormatTargetDepsSummary(tg.RequiredDeps, rich), Badge: badge, BadgeStatus: badgeSt,
			})
		}
	} else {
		components = eng.ListInstallableComponents(ctx)
		for i, c := range components {
			badge, badgeSt := i18n.T("未安装", "Not installed"), ui.StatusMuted
			if c.Installed {
				badge, badgeSt = i18n.T("已安装", "Installed"), ui.StatusOK
				if c.Version != "" {
					badge = i18n.T("已安装 ", "Installed ") + c.Version
				}
			}
			items = append(items, ui.MenuItem{
				Key: strconv.Itoa(i + 1), Title: c.DisplayName, Desc: c.Description, Badge: badge, BadgeStatus: badgeSt,
			})
		}
	}
	if len(components) == 0 {
		eng.UI.ClearScreen()
		return false, nil, errors.New(i18n.T("当前没有可安装的组件", "no installable components available"))
	}

	items = append(items, ui.MenuItem{Key: "0", Title: i18n.T("返回", "Back"), SpaceBefore: true})
	eng.UI.ClearScreen()
	eng.UI.Menu(
		i18n.T("安装组件", "Install Components"),
		i18n.T("便携运行依赖将自动按需补齐", "Portable runtimes are managed automatically"),
		items,
	)

	idx, rErr := promptNumberChoice(eng.UI, i18n.Tf("\n  请选择 [0-%d]: ", "\n  Select [0-%d]: ", len(components)), len(components))
	if rErr != nil || idx == 0 {
		return false, rErr, nil
	}

	res, runErr := eng.RunInstallWithDependencies(ctx, components[idx-1].ID)
	renderInstallResults(eng, res)
	return true, nil, runErr
}

func renderInstallResults(eng *engine.Engine, res *engine.InstallComponentsResult) {
	if res == nil {
		return
	}
	sep := i18n.T("：", ": ")
	for _, item := range res.Results {
		if item.Success {
			eng.UI.OK(fmt.Sprintf("%s%s%s", item.DisplayName, sep, item.Detail))
		} else {
			eng.UI.Fail(fmt.Sprintf("%s%s%s", item.DisplayName, sep, item.Detail))
		}
	}
}

type upgradeEntry struct {
	id          string
	displayName string
	currentVer  string
	latestVer   string
	extraNote   string
	external    bool
}

func formatUpgradeDesc(it upgradeEntry) string {
	cur := strings.TrimSpace(it.currentVer)
	if cur == "" {
		cur = i18n.T("已安装", "installed")
	}
	desc := fmt.Sprintf("%s → %s", cur, strings.TrimSpace(it.latestVer))
	if it.extraNote != "" {
		desc += "  ·  " + it.extraNote
	}
	return desc
}

func runMenuUpgrade(ctx context.Context, eng *engine.Engine) (needPause bool, readErr error, err error) {
	eng.UI.ClearScreen()
	eng.UI.Muted(i18n.T("正在检查组件与工具本体更新...", "Checking component and tool updates..."))

	isDev := selfupdate.IsDevVersion(eng.Version)
	var (
		summary    *engine.DeviceSummary
		inspectErr error
		selfRes    *selfupdate.CheckResult
		selfErr    error
		wg         sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		summary, inspectErr = eng.InspectDeviceWithOptions(ctx, engine.InspectOptions{ComponentsOnly: true, CheckUpdates: true})
	}()
	if !isDev {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sCtx, cancel := context.WithTimeout(ctx, selfUpdateCheckTimeout)
			defer cancel()
			selfRes, selfErr = eng.CheckSelfUpdate(sCtx, engine.UpdateOptions{})
		}()
	}
	wg.Wait()

	var upgrades []upgradeEntry
	var failedChecks []string
	var manualUpdates []string
	seenID := map[string]struct{}{}
	if inspectErr == nil && summary != nil {
		for _, tg := range summary.Targets {
			if !tg.Installed || !tg.UpdateAvailable {
				continue
			}
			spec, hasSpec := catalog.GetComponent(tg.TargetID)
			if hasSpec && !tg.Managed && spec.Driver != catalog.DriverMSStore && spec.Driver != catalog.DriverNpm {
				manualUpdates = append(manualUpdates, i18n.Tf("%s 有新版 %s，请通过原安装方式更新。", "%s %s is available. Update it using the original installation method.", tg.DisplayName, tg.LatestVersion))
				seenID[tg.TargetID] = struct{}{}
				continue
			}
			note := ""
			if tg.TargetID == catalog.ComponentCodexApp {
				note = "Microsoft Store"
			}
			external := hasSpec && spec.Driver == catalog.DriverNpm && !tg.Managed
			seenID[tg.TargetID] = struct{}{}
			upgrades = append(upgrades, upgradeEntry{
				id: tg.TargetID, displayName: tg.DisplayName,
				currentVer: tg.Version, latestVer: tg.LatestVersion, extraNote: note, external: external,
			})
		}
		for _, spec := range catalog.AllComponents() {
			if summary.Components[spec.ID].UpdateFailed {
				failedChecks = append(failedChecks, spec.DisplayName)
			}
			if spec.Role != catalog.RoleRuntime {
				continue
			}
			if _, dup := seenID[spec.ID]; dup {
				continue
			}
			c, ok := summary.Components[spec.ID]
			if !ok || !c.Installed || !c.UpdateAvailable {
				continue
			}
			if !c.Managed && spec.Driver != catalog.DriverMSStore && spec.Driver != catalog.DriverNpm {
				manualUpdates = append(manualUpdates, i18n.Tf("%s 有新版 %s，请通过原安装方式更新。", "%s %s is available. Update it using the original installation method.", spec.DisplayName, c.LatestVersion))
				continue
			}
			note := i18n.T("运行依赖", "Runtime")
			if spec.Driver == catalog.DriverMSStore {
				note = "Microsoft Store"
			}
			seenID[spec.ID] = struct{}{}
			upgrades = append(upgrades, upgradeEntry{
				id: spec.ID, displayName: spec.DisplayName,
				currentVer: c.Version, latestVer: c.LatestVersion, extraNote: note,
				external: spec.Driver == catalog.DriverNpm && !c.Managed,
			})
		}
	}
	if !isDev && selfErr == nil && selfRes != nil && selfRes.UpdateAvailable {
		upgrades = append(upgrades, upgradeEntry{
			id: "self", displayName: "agent-onboard",
			currentVer: eng.Version, latestVer: selfRes.RemoteVersion,
			extraNote: i18n.T("工具本体，单独升级", "Tool, update separately"),
		})
	}

	eng.UI.ClearScreen()
	if len(failedChecks) > 0 {
		eng.UI.Warn(i18n.T("未能检查更新：", "Could not check for updates: ") + strings.Join(failedChecks, ", "))
	}
	if len(upgrades) == 0 {
		eng.UI.CardStart(i18n.T("检查升级", "Check Updates"))
		for _, msg := range manualUpdates {
			eng.UI.Warn(msg)
		}
		if inspectErr != nil {
			eng.UI.Warn(i18n.T("组件更新检查未完成：", "Component update check failed: ") + inspectErr.Error())
		}
		if selfErr != nil {
			eng.UI.Warn(i18n.T("工具本体更新检查未完成：", "Self-update check failed: ") + selfErr.Error())
		}
		componentsCurrent := inspectErr == nil && len(failedChecks) == 0 && len(manualUpdates) == 0
		if componentsCurrent && selfErr == nil && !isDev {
			eng.UI.OK(i18n.T("所有已装组件与工具本体均已是最新版本。", "All installed components and agent-onboard are already up to date."))
		} else if componentsCurrent {
			eng.UI.OK(i18n.T("已装组件均已是最新版本。", "All installed components are already up to date."))
		}
		if isDev {
			eng.UI.Muted(i18n.Tf("当前为开发版本（%s），已跳过工具本体更新检查。", "Development build (%s); self-update check skipped.", eng.Version))
		}
		eng.UI.CardEnd()
		return true, nil, nil
	}
	for _, msg := range manualUpdates {
		eng.UI.Warn(msg)
	}

	items := make([]ui.MenuItem, 0, len(upgrades)+1)
	for i, it := range upgrades {
		items = append(items, ui.MenuItem{
			Key: strconv.Itoa(i + 1), Title: it.displayName, Desc: formatUpgradeDesc(it),
		})
	}
	items = append(items, ui.MenuItem{Key: "0", Title: i18n.T("返回", "Back"), Tier: ui.MenuTierMuted})
	eng.UI.Menu(i18n.T("可用升级", "Available Updates"), i18n.Tf("发现 %d 项更新", "%d update(s) found", len(upgrades)), items)
	if isDev {
		eng.UI.Muted(i18n.Tf("当前为开发版本（%s），已跳过工具本体更新检查。", "Development build (%s); self-update check skipped.", eng.Version))
	} else if selfErr != nil {
		eng.UI.Warn(i18n.T("工具本体更新检查未完成：", "Self-update check failed: ") + selfErr.Error())
	}

	choice, readErr := promptNumberChoice(eng.UI, i18n.Tf("\n  请选择 [0-%d]: ", "\n  Select [0-%d]: ", len(upgrades)), len(upgrades))
	if readErr != nil || choice == 0 {
		return false, readErr, nil
	}
	id := upgrades[choice-1].id
	if id == "self" {
		return true, nil, eng.RunUpdate(ctx, engine.UpdateOptions{})
	}
	selected := upgrades[choice-1]
	if selected.external && eng.UI.IsTTY() {
		ok, confirmErr := eng.UI.Confirm(i18n.Tf(
			"%s 无法确认可原地更新。是否保留原版并另装托管版后切换？(y/N): ",
			"%s cannot be confirmed for in-place updating. Keep the original and install a managed copy, then switch? (y/N): ",
			selected.displayName,
		))
		if confirmErr != nil || !ok {
			return true, confirmErr, nil
		}
		item := summary.Components[selected.id]
		res, err := eng.RunInstallExternalTakeover(ctx, selected.id, item.Location, item.Version)
		renderInstallResults(eng, res)
		return true, nil, err
	}
	res, err := eng.RunInstallSingleComponent(ctx, id)
	renderInstallResults(eng, res)
	return true, nil, err
}

func runMenuUninstall(ctx context.Context, eng *engine.Engine) (shouldExit bool, needPause bool, readErr error, err error) {
	eng.UI.ClearScreen()
	eng.UI.Muted(i18n.T("正在检测已安装组件...", "Inspecting installed components..."))
	uOpts, ok, np, isEOF := eng.PromptInstalledEnvUninstall(ctx)
	if isEOF {
		return false, false, io.EOF, nil
	}
	if !ok {
		return false, np, nil, nil
	}
	if uErr := eng.RunUninstall(ctx, uOpts); uErr != nil {
		return false, true, nil, uErr
	}
	exitAfter := uOpts.Target == "self"
	return exitAfter, !exitAfter, nil, nil
}

func runMenuAccount(ctx context.Context, eng *engine.Engine) (needPause bool, readErr error, err error) {
	eng.UI.ClearScreen()
	items := []ui.MenuItem{
		{Key: "1", Title: i18n.T("配置密钥", "Configure API Key"), Desc: i18n.T("离线写入 BaseURL 与 Key / 查看配置路径", "Offline Base URL & Key setup / config paths")},
		{Key: "2", Title: i18n.T("官方登录", "Official Login"), Desc: i18n.T("清理第三方冲突并登录 ChatGPT / Claude / Antigravity", "Clear third-party conflicts and sign in officially")},
		{Key: "3", Title: i18n.T("检测连通", "Test Connection"), Desc: i18n.T("纯内存测本地配置或临时 URL + Key（不改配置）", "In-memory test of saved or temporary URL + Key")},
		{Key: "0", Title: i18n.T("返回", "Back"), SpaceBefore: true, Tier: ui.MenuTierMuted},
	}
	eng.UI.Menu(i18n.T("账号配置", "Account Setup"), "", items)

	ch, rErr := eng.UI.PromptKey(i18n.T("\n  请选择 [0-3]: ", "\n  Select [0-3]: "), "0123", false)
	if rErr != nil {
		return false, rErr, nil
	}
	switch ch {
	case '1':
		return runMenuConfigure(ctx, eng)
	case '2':
		return runMenuOfficialLogin(ctx, eng)
	case '3':
		return runMenuVerify(ctx, eng, false)
	default:
		return false, nil, nil
	}
}

func runMenuInspect(ctx context.Context, eng *engine.Engine) (needPause bool, readErr error, err error) {
	eng.UI.ClearScreen()
	eng.UI.Muted(i18n.T("正在检测设备与运行环境...", "Inspecting device and runtime environment..."))
	summary, err := eng.InspectDeviceWithOptions(ctx, engine.InspectOptions{Diagnostics: true, CheckUpdates: true})
	if err != nil {
		eng.UI.ClearScreen()
		return true, nil, err
	}
	eng.UI.ClearScreen()
	eng.RenderDeviceSummary(summary, false)

	expanded := false
	for {
		canExpand := !expanded && len(summary.AdvancedItems) > 0
		prompt := i18n.T("\n  [0/回车] 返回主菜单: ", "\n  [0/Enter] Back: ")
		valid := "0"
		if canExpand {
			prompt = i18n.T("\n  [d] 展开高级详情  [0/回车] 返回主菜单: ", "\n  [d] Expand details  [0/Enter] Back: ")
			valid = "d0"
		}
		ch, rErr := eng.UI.PromptKey(prompt, valid, true)
		if rErr != nil {
			return false, rErr, nil
		}
		if canExpand && ch == 'd' {
			expanded = true
			eng.UI.ClearScreen()
			eng.RenderDeviceSummary(summary, true)
			continue
		}
		return false, nil, nil
	}
}

func runMenuOfficialLogin(ctx context.Context, eng *engine.Engine) (needPause bool, readErr error, err error) {
	eng.UI.ClearScreen()
	all := menuRegistry(eng).List()
	if len(all) == 0 {
		return true, nil, errors.New(i18n.T("未注册任何 AI 助手适配器", "no AI assistant adapters registered"))
	}
	adapter := all[0]
	if len(all) >= 2 {
		items := make([]ui.MenuItem, 0, len(all)+1)
		for i, a := range all {
			items = append(items, ui.MenuItem{Key: strconv.Itoa(i + 1), Title: a.Meta().DisplayName, Desc: a.Meta().ShortDesc})
		}
		items = append(items, ui.MenuItem{Key: "0", Title: i18n.T("返回", "Back"), SpaceBefore: true})
		eng.UI.Menu(i18n.T("官方登录 — 请选择助手", "Official Login — Select Assistant"), "", items)
		idx, rErr := promptNumberChoice(eng.UI, i18n.Tf("\n  请选择 [0-%d]: ", "\n  Select [0-%d]: ", len(all)), len(all))
		if rErr != nil || idx == 0 {
			return false, rErr, nil
		}
		adapter = all[idx-1]
	}
	return runOfficialLoginForAdapter(ctx, eng, adapter)
}

func runOfficialLoginForAdapter(ctx context.Context, eng *engine.Engine, adapter agent.Adapter) (needPause bool, readErr error, err error) {
	targetID := adapter.Meta().ID
	if st, ok := eng.InspectAuth(adapter); ok && st.OAuthPresent {
		if st.State == config.CredOfficialOAuth {
			eng.UI.Info(i18n.Tf("%s 当前已处于官方账号登录状态。", "%s is already signed in with an official account.", adapter.Meta().DisplayName))
			relogin, cErr := eng.UI.Confirm(i18n.T("是否重新登录或切换其他官方账号？(y/N): ", "Sign in again or switch official account? (y/N): "))
			if errors.Is(cErr, io.EOF) {
				return false, io.EOF, nil
			}
			if cErr != nil {
				return true, nil, cErr
			}
			if !relogin {
				return false, nil, nil
			}
			acted, isEOF, lErr := eng.RunLoginCLIFromMenu(ctx, engine.OfficialLoginOptions{AgentID: targetID, Relogin: true})
			if isEOF {
				return false, io.EOF, nil
			}
			return acted, nil, lErr
		}
		items := []ui.MenuItem{
			{Key: "1", Title: i18n.T("秒切回本地已登录官方账号", "Switch back to local official session"), Desc: i18n.T("推荐，原 API Key 自动存入保险箱", "Recommended; current API Key saved to vault"), Tier: ui.MenuTierPrimary},
			{Key: "2", Title: i18n.T("重新登录 / 切换其他官方账号", "Re-login / switch official account"), Desc: i18n.T("检测连通并打开官方登录流程", "Check connectivity and launch login")},
			{Key: "0", Title: i18n.T("返回", "Back"), SpaceBefore: true},
		}
		eng.UI.Menu(i18n.Tf("检测到 %s 本地官方凭证", "Local %s Official Session Detected", adapter.Meta().DisplayName), "", items)
		ch, rErr := eng.UI.PromptKey(i18n.T("\n  请选择 [1/2/0，回车默认 1]: ", "\n  Select [1/2/0, Enter for 1]: "), "012", true)
		if rErr != nil {
			return false, rErr, nil
		}
		var acted, isEOF bool
		var lErr error
		switch ch {
		case '0':
			return false, nil, nil
		case '2':
			acted, isEOF, lErr = eng.RunLoginCLIFromMenu(ctx, engine.OfficialLoginOptions{AgentID: targetID, Relogin: true})
		default:
			acted, isEOF, lErr = eng.RunLoginCLIFromMenu(ctx, engine.OfficialLoginOptions{AgentID: targetID})
		}
		if isEOF {
			return false, io.EOF, nil
		}
		return acted, nil, lErr
	}
	acted, isEOF, lErr := eng.RunLoginCLIFromMenu(ctx, engine.OfficialLoginOptions{AgentID: targetID})
	if isEOF {
		return false, io.EOF, nil
	}
	return acted, nil, lErr
}

func runMenuVerify(ctx context.Context, eng *engine.Engine, forceTemp bool) (needPause bool, readErr error, err error) {
	eng.UI.ClearScreen()
	if !forceTemp {
		configured := eng.ConfiguredAgents()
		if len(configured) == 1 {
			err := eng.RunVerifyWithOptions(ctx, engine.VerifyOptions{Agent: configured[0].Meta().ID})
			eng.UI.Muted(i18n.T(
				"提示：如需纯内存检测临时 URL + Key（不改本地配置），可运行 agent-onboard verify --base-url <URL>。",
				"Tip: To test a temporary URL + Key in memory without changing local config, run `agent-onboard verify --base-url <URL>`.",
			))
			return true, nil, err
		}
		if len(configured) >= 2 {
			items := make([]ui.MenuItem, 0, len(configured)+2)
			for i, a := range configured {
				items = append(items, ui.MenuItem{Key: strconv.Itoa(i + 1), Title: a.Meta().DisplayName})
			}
			items = append(items,
				ui.MenuItem{Key: "T", Title: i18n.T("检测临时 URL + Key", "Test temporary URL + Key"), SpaceBefore: true},
				ui.MenuItem{Key: "0", Title: i18n.T("返回", "Back"), Tier: ui.MenuTierMuted},
			)
			eng.UI.Menu(i18n.T("检测连通 — 请选择助手", "Test Connection — Select Assistant"), "", items)

			if len(configured) <= 9 {
				ch, rErr := eng.UI.PromptKey(
					i18n.Tf("\n  请选择 [1-%d / T / 0]: ", "\n  Select [1-%d / T / 0]: ", len(configured)),
					allowedDigits(len(configured))+"t",
					false,
				)
				if rErr != nil {
					return false, rErr, nil
				}
				switch {
				case ch == 't':
					forceTemp = true
					eng.UI.ClearScreen()
				case ch >= '1' && ch <= byte('0'+len(configured)):
					return true, nil, eng.RunVerifyWithOptions(ctx, engine.VerifyOptions{Agent: configured[int(ch-'1')].Meta().ID})
				default:
					return false, nil, nil
				}
			} else {
				idx, rErr := promptNumberChoice(eng.UI, i18n.Tf("\n  请选择 [0-%d]: ", "\n  Select [0-%d]: ", len(configured)), len(configured))
				if rErr != nil || idx == 0 {
					return false, rErr, nil
				}
				return true, nil, eng.RunVerifyWithOptions(ctx, engine.VerifyOptions{Agent: configured[idx-1].Meta().ID})
			}
		}
	}

	target, rErr, pErr := promptMenuAdapter(eng, i18n.T("纯内存临时检测 — 请选择助手协议", "In-Memory Test — Select Assistant Protocol"), false)
	if pErr != nil || rErr != nil || target == nil {
		return pErr != nil, rErr, pErr
	}
	return runTempVerifyForTarget(ctx, eng, target.Meta().ID)
}

func runTempVerifyForTarget(ctx context.Context, eng *engine.Engine, targetID string) (needPause bool, readErr error, err error) {
	rawBase, bErr := eng.UI.PromptLine(i18n.T("请输入待测接口地址（BaseURL，纯内存检测不落盘）：", "Enter Base URL to test (in-memory, not saved): "))
	if bErr != nil {
		return false, bErr, nil
	}
	rawBase = strings.TrimSpace(rawBase)
	if rawBase == "" {
		eng.UI.Info(i18n.T("已取消检测。", "Test canceled."))
		return false, nil, nil
	}
	rawKey, kErr := eng.UI.PromptSecret(i18n.T("请输入待测 API Key（输入已关闭回显，回车确认）：", "Enter API Key to test (input hidden, press Enter): "))
	if kErr != nil {
		return false, kErr, nil
	}
	rawKey = strings.TrimSpace(rawKey)
	if rawKey == "" {
		eng.UI.Info(i18n.T("已取消检测。", "Test canceled."))
		return false, nil, nil
	}
	eng.UI.RegisterSecret(rawKey)
	rawModel, mErr := eng.UI.PromptLine(i18n.T("可选：指定模型 ID（直接回车自动挑选）：", "Optional: Model ID (press Enter to auto-select): "))
	if mErr != nil {
		return false, mErr, nil
	}
	res, err := eng.TestConfigDirect(ctx, engine.DirectConfigureOptions{Agent: targetID, BaseURL: rawBase, APIKey: rawKey, Model: strings.TrimSpace(rawModel)})
	if err != nil {
		return true, nil, err
	}
	eng.RenderTestConfigResult(res)
	return true, nil, nil
}

func targetMenuBadge(tg engine.TargetStatus) (string, ui.StatusKind) {
	ver := strings.TrimSpace(tg.Version)
	switch tg.EnvState {
	case engine.EnvStateOutdated:
		if tg.UpdateAvailable && tg.LatestVersion != "" {
			return i18n.T("↑ 可更新至 ", "↑ Update to ") + tg.LatestVersion, ui.StatusWarn
		}
		if ver != "" {
			return ver + i18n.T(" · 依赖可升", " · Dep update"), ui.StatusWarn
		}
		return i18n.T("依赖可升", "Dep update"), ui.StatusWarn
	case engine.EnvStateLatest:
		if ver != "" {
			return i18n.T("已安装 ", "Installed ") + ver, ui.StatusOK
		}
		return i18n.T("已安装", "Installed"), ui.StatusOK
	default:
		if tg.Installed {
			return i18n.T("缺必需依赖", "Missing dep"), ui.StatusWarn
		}
		return i18n.T("未安装", "Not installed"), ui.StatusMuted
	}
}

func promptMenuAdapter(eng *engine.Engine, title string, showConfigBadge bool) (agent.Adapter, error, error) {
	allAgents := menuRegistry(eng).List()
	if len(allAgents) == 0 {
		return nil, nil, errors.New(i18n.T("未注册任何 AI 助手适配器", "no AI assistant adapters registered"))
	}
	if len(allAgents) == 1 {
		return allAgents[0], nil, nil
	}
	items := make([]ui.MenuItem, 0, len(allAgents)+1)
	for i, a := range allAgents {
		it := ui.MenuItem{Key: strconv.Itoa(i + 1), Title: a.Meta().DisplayName, Desc: a.Meta().ShortDesc}
		if showConfigBadge {
			it.Badge, it.BadgeStatus = i18n.T("未配置", "Not configured"), ui.StatusMuted
			if st, ok := eng.InspectAuth(a); ok && (st.State == config.CredAPIKey || st.State == config.CredOfficialOAuth) {
				it.Badge, it.BadgeStatus = i18n.T("已配置", "Configured"), ui.StatusOK
			}
		}
		items = append(items, it)
	}
	items = append(items, ui.MenuItem{Key: "0", Title: i18n.T("返回", "Back"), SpaceBefore: true})
	eng.UI.Menu(title, "", items)
	idx, rErr := promptNumberChoice(eng.UI, i18n.Tf("\n  请选择 [0-%d]: ", "\n  Select [0-%d]: ", len(allAgents)), len(allAgents))
	if rErr != nil || idx == 0 {
		return nil, rErr, nil
	}
	return allAgents[idx-1], nil, nil
}

func runMenuConfigure(ctx context.Context, eng *engine.Engine) (acted bool, readErr error, err error) {
	eng.UI.ClearScreen()
	target, rErr, pErr := promptMenuAdapter(eng, i18n.T("配置接口与密钥 — 请选择助手", "Configure API & Key — Select Assistant"), true)
	if pErr != nil || rErr != nil || target == nil {
		return false, rErr, pErr
	}
	return runConfigureForAdapter(ctx, eng, target)
}

func runConfigureForAdapter(ctx context.Context, eng *engine.Engine, target agent.Adapter) (acted bool, readErr error, err error) {
	meta := target.Meta()
	modeItems := []ui.MenuItem{
		{Key: "1", Title: i18n.T("工具帮我配置", "Guided Setup"), Desc: i18n.T("输入 BaseURL 与 API Key，离线原样安全写入（不发网络请求）", "Enter Base URL and API Key; offline verbatim save (no network requests)"), Badge: i18n.T("推荐", "Recommended"), BadgeStatus: ui.StatusOK},
		{Key: "2", Title: i18n.T("自行配置（跳过）", "Manual Setup (Skip)"), Desc: i18n.T("仅展示配置文件所在路径，不做任何写入", "Show config file paths only without writing anything")},
		{Key: "0", Title: i18n.T("返回", "Back"), SpaceBefore: true},
	}
	eng.UI.ClearScreen()
	eng.UI.Menu(i18n.Tf("配置 %s — 选择方式", "Configure %s — Choose Mode", meta.DisplayName), "", modeItems)

	mode, rErr := promptNumberChoice(eng.UI, i18n.T("\n  请选择 [0-2]: ", "\n  Select [0-2]: "), 2)
	if rErr != nil {
		return false, rErr, nil
	}
	switch mode {
	case 1:
		cErr := eng.RunConfigure(ctx, engine.ConfigureOptions{Agent: meta.ID})
		if cErr == nil {
			printPostConfigureHintIfNeeded(eng, meta.ID)
		}
		return true, nil, cErr
	case 2:
		PrintManualConfigPaths(eng, target)
		return true, nil, nil
	default:
		return false, nil, nil
	}
}

// PrintManualConfigPaths prints the read-only configuration file paths for the
// selected adapter when the user opts to configure manually (skipping tool writes).
func PrintManualConfigPaths(eng *engine.Engine, adapter agent.Adapter) {
	if eng == nil || adapter == nil || eng.UI == nil {
		return
	}
	meta := adapter.Meta()
	paths := eng.ConfigPaths(adapter)

	eng.UI.CardStart(i18n.Tf("%s 配置文件路径（已跳过自动配置）", "%s Config Paths (Auto-Setup Skipped)", meta.DisplayName))
	for _, p := range paths {
		eng.UI.CardLine(p)
	}
	eng.UI.CardMuted(i18n.T(
		"你可以按上述路径自行编辑保存，完成后可随时在主菜单选择 [4] 账号配置 → [3] 检测连通。",
		"Edit and save these files manually, then use [4] Account Setup -> [3] Test Connection from the main menu anytime.",
	))
	eng.UI.CardEnd()
}
