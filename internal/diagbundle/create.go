package diagbundle

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dingjiai/agent-onboard/internal/redact"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

const (
	maxLogFiles        = 5
	maxStateBytes      = 256 << 10 // 256 KiB for state.json
	maxTotalBytes      = 8 << 20   // 8 MiB total uncompressed across all zip entries
	readmeReserveBytes = 16 << 10  // reserved budget for README.txt manifest
)

// Package-level var so unit tests can exercise log tail truncation without scanning MiB fixtures under -race.
var maxLogFileBytes = 1 << 20 // 1 MiB per log file (tail complete lines preserved)

// Options configures diagnostic bundle creation.
type Options struct {
	AppHome           string
	CodexHome         string
	AgentHomes        []string
	ExtraDeniedFiles  []string
	ExtraExcludedDirs []string
	Version           string
	Report            any
	OutputPath        string
	Secrets           []string
	NowFn             func() time.Time
	DesktopDirFn      func() (string, error)
	UserHomeDirFn     func() (string, error)
	CwdFn             func() (string, error)
	TempDirFn         func() string
}

// Result describes the created diagnostic zip archive.
type Result struct {
	Path          string
	FilesIncluded []string
	TruncatedLogs []string
	Warnings      []string
	BytesWritten  int64
}

type bundleEntry struct {
	name string
	data []byte
}

var bundleSecretEnvVars = []string{
	"AGENT_ONBOARD_API_KEY",
	"OPENAI_API_KEY",
	"ANTHROPIC_API_KEY",
	"ANTHROPIC_AUTH_TOKEN",
	"CLAUDE_CODE_OAUTH_TOKEN",
}

// Create builds a strictly allowlisted, redacted diagnostic zip archive.
//
// When opts.OutputPath is non-empty, Create writes strictly to that target path (or
// appends the default filename if opts.OutputPath is an existing non-symlink directory)
// without silently falling back elsewhere. When opts.OutputPath is empty, Create attempts
// writable candidate directories in order: Known Desktop -> UserProfile Desktop ->
// CWD -> TempDir, recording a clear Chinese warning if Desktop is blocked (for example
// by Windows Defender Controlled Folder Access).
func Create(opts Options) (Result, error) {
	now := time.Now()
	if opts.NowFn != nil {
		now = opts.NowFn()
	}

	masker := newBundlePathMasker(opts)
	secrets := collectBundleSecrets(opts.Secrets)

	var (
		entries       []bundleEntry
		truncatedLogs []string
		warnings      []string
		usedBytes     int
	)
	contentBudget := maxTotalBytes - readmeReserveBytes

	// 1. doctor.json (from opts.Report if provided)
	if opts.Report != nil {
		rawReport, err := marshalBundleJSONNoEscape(opts.Report)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("序列化 doctor.json 失败，已跳过：%s", scrubBundleText(err.Error(), masker, secrets)))
		} else {
			scrubbed, _, err := redact.ScrubJSONWithTransform(rawReport, true, bundleStringTransform(masker), secrets...)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("脱敏 doctor.json 失败，已跳过：%s", scrubBundleText(err.Error(), masker, secrets)))
			} else if len(scrubbed) > contentBudget-usedBytes {
				warnings = append(warnings, "doctor.json 超过诊断包总容量上限，已跳过")
			} else {
				entries = append(entries, bundleEntry{name: "doctor.json", data: scrubbed})
				usedBytes += len(scrubbed)
			}
		}
	}

	// 2. AppHome root symlink/reparse guard (DU-P0-3) -> state.json & logs/run-*.jsonl
	if appHome := strings.TrimSpace(opts.AppHome); appHome != "" {
		cleanHome := filepath.Clean(appHome)
		homeSafe, homeWarn := checkAppHomeSafe(cleanHome, masker, secrets)
		if homeWarn != "" {
			warnings = append(warnings, homeWarn)
		}
		if homeSafe {
			statePath := filepath.Join(cleanHome, "state.json")
			if data, warn, ok := readAndScrubStateFile(cleanHome, statePath, contentBudget-usedBytes, masker, secrets); ok {
				entries = append(entries, bundleEntry{name: "state.json", data: data})
				usedBytes += len(data)
				if warn != "" {
					warnings = append(warnings, warn)
				}
			} else if warn != "" {
				warnings = append(warnings, warn)
			}

			// 3. Up to 5 newest logs/run-*.jsonl files (non-symlink, <= 1 MiB tail each)
			logEntries, logTruncated, logWarnings := collectLogEntries(
				cleanHome,
				filepath.Join(cleanHome, "logs"),
				contentBudget-usedBytes,
				masker,
				secrets,
				opts.ExtraDeniedFiles,
				opts.ExtraExcludedDirs,
			)
			for _, e := range logEntries {
				entries = append(entries, e)
				usedBytes += len(e.data)
			}
			truncatedLogs = append(truncatedLogs, logTruncated...)
			warnings = append(warnings, logWarnings...)
		}
	}

	// 4. README.txt manifest (prepended first, truncated strictly on UTF-8 rune boundary)
	includedNames := make([]string, 0, len(entries)+1)
	includedNames = append(includedNames, "README.txt")
	for _, e := range entries {
		includedNames = append(includedNames, e.name)
	}
	readmeData := buildReadme(now, opts.Version, includedNames, truncatedLogs)
	if remaining := maxTotalBytes - usedBytes; len(readmeData) > remaining {
		readmeData = truncateUTF8Bytes(readmeData, remaining)
	}
	allEntries := make([]bundleEntry, 0, len(entries)+1)
	allEntries = append(allEntries, bundleEntry{name: "README.txt", data: readmeData})
	allEntries = append(allEntries, entries...)

	defaultFilename := fmt.Sprintf("agent-onboard-diag-%s.zip", now.Format("20060102-150405"))

	if explicit := strings.TrimSpace(opts.OutputPath); explicit != "" {
		return writeExplicitOutput(explicit, defaultFilename, allEntries, includedNames, truncatedLogs, warnings, now, opts)
	}
	return writeFallbackOutput(defaultFilename, allEntries, includedNames, truncatedLogs, warnings, now, masker, secrets, opts)
}

func collectBundleSecrets(explicit []string) []string {
	out := make([]string, 0, len(explicit)+len(bundleSecretEnvVars))
	for _, s := range explicit {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	for _, envKey := range bundleSecretEnvVars {
		if v := strings.TrimSpace(os.Getenv(envKey)); len(v) >= 6 {
			out = append(out, v)
		}
	}
	return out
}

func bundleStringTransform(masker *redact.PathMasker) func(string) string {
	return func(s string) string {
		out := ui.ScrubNonASCIIDelimitedURLCredentials(s)
		if masker != nil {
			out = masker.Mask(out)
		}
		return out
	}
}

func scrubBundleText(s string, masker *redact.PathMasker, secrets []string) string {
	out := ui.ScrubLogText(s, secrets...)
	if masker != nil {
		out = masker.Mask(out)
	}
	return out
}

func marshalBundleJSONNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func newBundlePathMasker(opts Options) *redact.PathMasker {
	tempDir := ""
	if opts.TempDirFn != nil {
		tempDir = strings.TrimSpace(opts.TempDirFn())
	} else {
		tempDir = strings.TrimSpace(os.TempDir())
	}

	userHome := ""
	if opts.UserHomeDirFn != nil {
		if h, err := opts.UserHomeDirFn(); err == nil {
			userHome = strings.TrimSpace(h)
		}
	} else {
		if h, err := os.UserHomeDir(); err == nil {
			userHome = strings.TrimSpace(h)
		}
	}

	appHome := strings.TrimSpace(opts.AppHome)
	localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
	appData := strings.TrimSpace(os.Getenv("APPDATA"))

	agentHomes := make([]string, 0, len(opts.AgentHomes)+1)
	if ch := strings.TrimSpace(opts.CodexHome); ch != "" {
		agentHomes = append(agentHomes, ch)
	}
	for _, ah := range opts.AgentHomes {
		if trimmed := strings.TrimSpace(ah); trimmed != "" {
			agentHomes = append(agentHomes, trimmed)
		}
	}

	var extraRules []redact.PathRule
	addExtraWithVariants := func(raw, placeholder string, priority int) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return
		}
		extraRules = append(extraRules, redact.PathRule{
			Path:        trimmed,
			Placeholder: placeholder,
			Priority:    priority,
		})
		shortP, longP := resolvePlatformPathAliases(trimmed)
		if shortP != "" && !strings.EqualFold(shortP, trimmed) {
			extraRules = append(extraRules, redact.PathRule{
				Path:        shortP,
				Placeholder: placeholder,
				Priority:    priority,
			})
		}
		if longP != "" && !strings.EqualFold(longP, trimmed) {
			extraRules = append(extraRules, redact.PathRule{
				Path:        longP,
				Placeholder: placeholder,
				Priority:    priority,
			})
		}
	}

	// Register OS environment variants alongside primary roots (plus 8.3 short & long aliases).
	addExtraWithVariants(os.Getenv("TEMP"), redact.PlaceholderTemp, 5)
	addExtraWithVariants(os.Getenv("TMP"), redact.PlaceholderTemp, 5)
	addExtraWithVariants(os.Getenv("USERPROFILE"), redact.PlaceholderHome, 1)
	addExtraWithVariants(os.Getenv("HOME"), redact.PlaceholderHome, 1)

	userShort, userLong := resolvePlatformPathAliases(userHome)
	if userLong != "" && !strings.EqualFold(userLong, userHome) {
		extraRules = append(extraRules, redact.PathRule{Path: userLong, Placeholder: redact.PlaceholderHome, Priority: 1})
	}
	appShort, appLong := resolvePlatformPathAliases(appHome)
	if appLong != "" && !strings.EqualFold(appLong, appHome) {
		extraRules = append(extraRules, redact.PathRule{Path: appLong, Placeholder: redact.PlaceholderAppHome, Priority: 4})
	}
	tempShort, tempLong := resolvePlatformPathAliases(tempDir)
	if tempLong != "" && !strings.EqualFold(tempLong, tempDir) {
		extraRules = append(extraRules, redact.PathRule{Path: tempLong, Placeholder: redact.PlaceholderTemp, Priority: 5})
	}
	localShort, localLong := resolvePlatformPathAliases(localAppData)
	if localLong != "" && !strings.EqualFold(localLong, localAppData) {
		extraRules = append(extraRules, redact.PathRule{Path: localLong, Placeholder: redact.PlaceholderLocalAppData, Priority: 3})
	}
	roamShort, roamLong := resolvePlatformPathAliases(appData)
	if roamLong != "" && !strings.EqualFold(roamLong, appData) {
		extraRules = append(extraRules, redact.PathRule{Path: roamLong, Placeholder: redact.PlaceholderAppData, Priority: 2})
	}

	expandedAgentHomes := make([]string, 0, len(agentHomes)*2)
	for _, ah := range agentHomes {
		expandedAgentHomes = append(expandedAgentHomes, ah)
		sh, lg := resolvePlatformPathAliases(ah)
		if sh != "" && !strings.EqualFold(sh, ah) {
			expandedAgentHomes = append(expandedAgentHomes, sh)
		}
		if lg != "" && !strings.EqualFold(lg, ah) {
			expandedAgentHomes = append(expandedAgentHomes, lg)
		}
	}

	return redact.NewPathMasker(redact.PathMaskerOptions{
		UserHome:          userHome,
		UserHomeShort:     userShort,
		AppHome:           appHome,
		AppHomeShort:      appShort,
		TempDir:           tempDir,
		TempDirShort:      tempShort,
		LocalAppData:      localAppData,
		LocalAppDataShort: localShort,
		AppData:           appData,
		AppDataShort:      roamShort,
		AgentHomes:        expandedAgentHomes,
		ExtraRules:        extraRules,
		CaseSensitive:     runtime.GOOS != "windows",
	})
}

func truncateUTF8Bytes(b []byte, maxBytes int) []byte {
	if maxBytes <= 0 {
		return nil
	}
	if len(b) <= maxBytes {
		return b
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(b[cut]) {
		cut--
	}
	return b[:cut]
}

func buildReadme(now time.Time, version string, filesIncluded, truncatedLogs []string) []byte {
	ver := strings.TrimSpace(version)
	if ver == "" {
		ver = "unknown"
	}
	var b strings.Builder
	b.WriteString("agent-onboard 诊断信息包 (Diagnostic Bundle)\n")
	b.WriteString("==========================================\n\n")
	fmt.Fprintf(&b, "生成时间 (UTC): %s\n", now.UTC().Format(time.RFC3339))
	fmt.Fprintf(&b, "工具版本: %s\n\n", ver)

	b.WriteString("包含文件:\n")
	for _, f := range filesIncluded {
		fmt.Fprintf(&b, "  - %s\n", f)
	}
	b.WriteString("\n")

	if len(truncatedLogs) > 0 {
		b.WriteString("已按 1 MiB 尾部截断的日志:\n")
		for _, f := range truncatedLogs {
			fmt.Fprintf(&b, "  - %s\n", f)
		}
		b.WriteString("\n")
	}

	b.WriteString("隐私与脱敏说明:\n")
	b.WriteString("  1. 本诊断包采用严格白名单，绝不包含 auth.json、config.toml、settings.json、.claude.json、私钥 (*.pem/*.key) 及配置备份 (backup-agent-onboard/*)。\n")
	b.WriteString("  2. API Key、Bearer/Basic 凭据、URL 账号密码及敏感字段均已替换为 [已脱敏]。\n")
	b.WriteString("  3. 本机用户与应用目录路径前缀已替换为 <APPHOME>、<HOME>、<LOCALAPPDATA>、<APPDATA>、<TEMP>。\n")
	b.WriteString("  4. 分享给技术支持前，仍建议您快速浏览压缩包内容以确认符合隐私预期。\n")
	return []byte(b.String())
}
