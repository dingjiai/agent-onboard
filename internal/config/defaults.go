package config

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/i18n"
)

// PresetKind defines how a declarative DefaultRule merges into and retracts from a config map.
type PresetKind string

const (
	PresetKindScalar       PresetKind = ""
	PresetKindWorkspaceMap PresetKind = "workspace_map"
	PresetKindWorkspaceArr PresetKind = "workspace_arr"
)

// PresetControl defines the UI control used to edit a preset rule.
type PresetControl string

const (
	PresetControlSwitch PresetControl = "switch"
	PresetControlSelect PresetControl = "select"
	PresetControlText   PresetControl = "text"

	// MaxSelectPresetOptions caps dropdown controls; larger enums use text inputs instead.
	MaxSelectPresetOptions = 20
)

// PresetOption describes a single selectable value for a PresetControlSelect rule.
type PresetOption struct {
	Value   string `json:"value"`
	LabelZH string `json:"label_zh,omitempty"`
	LabelEN string `json:"label_en,omitempty"`
	DescZH  string `json:"desc_zh,omitempty"`
	DescEN  string `json:"desc_en,omitempty"`
}

// DefaultRule declaratively specifies an out-of-box Set-if-Absent default or toggleable preset
// so PreviewDefaults, Write, ApplyPresets, and GUI advanced options derive from a single table.
type DefaultRule struct {
	Key                 string
	DisplayKey          string
	Control             PresetControl
	Options             []PresetOption
	FileKey             string
	Path                []string
	Value               any
	ExtraFields         map[string]any
	Kind                PresetKind
	WorkspaceSlash      bool
	WorkspaceLowerWin   bool
	ValuePreview        string
	DescZH              string
	DescEN              string
	DefaultOff          bool
	DefaultLocalePrefix string
	Tier                int
	TargetOS            string
	ApplyLabel          string
	KeptLabel           string
	WrapUpNote          string
}

// PresetItem is the secret-free, UI-ready view of a single preset rule.
type PresetItem struct {
	Key          string         `json:"key"`
	DisplayKey   string         `json:"display_key"`
	Control      PresetControl  `json:"control"`
	ValuePreview string         `json:"value_preview"`
	DefaultValue string         `json:"default_value,omitempty"`
	Value        string         `json:"value,omitempty"`
	Options      []PresetOption `json:"options,omitempty"`
	DescZH       string         `json:"desc_zh"`
	DescEN       string         `json:"desc_en"`
	DefaultOn    bool           `json:"default_on"`
	Enabled      bool           `json:"enabled"`
}

// PresetSyncOptions controls centralized preset application and retraction on a config map.
type PresetSyncOptions struct {
	TargetOS     string
	Locale       string
	WorkspaceDir string
	Prefs        map[string]bool
	Values       map[string]string
	Explicit     bool
	Managed      []string
}

// PresetSyncResult summarizes mutations produced by SyncPresetsInMap.
type PresetSyncResult struct {
	Modified     bool
	Applied      []string
	CreatedPaths [][]string
	Managed      []string
}

// DotPath returns the dotted path representation of r.Path (or r.Key when Path is empty).
func (r DefaultRule) DotPath() string {
	if len(r.Path) == 0 {
		return r.Key
	}
	return strings.Join(r.Path, ".")
}

// EffectiveDisplayKey returns DisplayKey when set, otherwise Key.
func (r DefaultRule) EffectiveDisplayKey() string {
	if strings.TrimSpace(r.DisplayKey) != "" {
		return strings.TrimSpace(r.DisplayKey)
	}
	return r.Key
}

// EffectiveControl returns Control when set, defaulting to PresetControlSwitch.
func (r DefaultRule) EffectiveControl() PresetControl {
	switch r.Control {
	case PresetControlSelect, PresetControlText, PresetControlSwitch:
		return r.Control
	default:
		return PresetControlSwitch
	}
}

// FormatPresetValue converts a typed preset config value into its UI string representation.
func FormatPresetValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case []string:
		return strings.Join(x, ", ")
	case []any:
		parts := make([]string, 0, len(x))
		for _, it := range x {
			if s := strings.TrimSpace(FormatPresetValue(it)); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, ", ")
	case bool:
		return strconv.FormatBool(x)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case int32:
		return strconv.FormatInt(int64(x), 10)
	case uint64:
		return strconv.FormatUint(x, 10)
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	default:
		return fmt.Sprint(x)
	}
}

// ParsePresetValue parses a UI string value according to rule.Value's concrete type.
// Empty input returns empty=true so callers can retract/delete the key.
func ParsePresetValue(rule DefaultRule, raw string) (val any, empty bool, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, true, nil
	}
	if containsControlChar(trimmed) {
		return nil, false, fmt.Errorf(
			i18n.T("预设项 %s 的值不能包含换行符或控制字符", "preset %s value must not contain newlines or control characters"),
			rule.EffectiveDisplayKey(),
		)
	}
	switch rule.Value.(type) {
	case []string:
		norm := strings.ReplaceAll(trimmed, "，", ",")
		parts := strings.Split(norm, ",")
		items := make([]string, 0, len(parts))
		for _, p := range parts {
			s := strings.TrimSpace(p)
			if s != "" && !slices.Contains(items, s) {
				items = append(items, s)
			}
		}
		if len(items) == 0 {
			return nil, true, nil
		}
		return items, false, nil
	case int:
		n, pErr := strconv.Atoi(trimmed)
		if pErr != nil {
			return nil, false, fmt.Errorf(
				i18n.T("预设项 %s 需要整数值", "preset %s requires an integer value"),
				rule.EffectiveDisplayKey(),
			)
		}
		return n, false, nil
	case int64:
		n, pErr := strconv.ParseInt(trimmed, 10, 64)
		if pErr != nil {
			return nil, false, fmt.Errorf(
				i18n.T("预设项 %s 需要整数值", "preset %s requires an integer value"),
				rule.EffectiveDisplayKey(),
			)
		}
		return n, false, nil
	case float64:
		f, pErr := strconv.ParseFloat(trimmed, 64)
		if pErr != nil {
			return nil, false, fmt.Errorf(
				i18n.T("预设项 %s 需要数值", "preset %s requires a numeric value"),
				rule.EffectiveDisplayKey(),
			)
		}
		return f, false, nil
	case bool:
		b, pErr := strconv.ParseBool(strings.ToLower(trimmed))
		if pErr != nil {
			return nil, false, fmt.Errorf(
				i18n.T("预设项 %s 需要布尔值（true/false）", "preset %s requires a boolean value (true/false)"),
				rule.EffectiveDisplayKey(),
			)
		}
		return b, false, nil
	default:
		return trimmed, false, nil
	}
}

func toFloat64(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case int32:
		return float64(x), true
	case uint64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case float64:
		return x, true
	case float32:
		return float64(x), true
	default:
		return 0, false
	}
}

func toStringSlice(v any) ([]string, bool) {
	switch x := v.(type) {
	case []string:
		return x, true
	case []any:
		out := make([]string, 0, len(x))
		for _, it := range x {
			s, ok := it.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	default:
		return nil, false
	}
}

func presetValuesEqual(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if fa, okA := toFloat64(a); okA {
		if fb, okB := toFloat64(b); okB {
			return fa == fb
		}
		return false
	}
	if sa, okA := toStringSlice(a); okA {
		if sb, okB := toStringSlice(b); okB {
			return slices.Equal(sa, sb)
		}
		return false
	}
	switch xa := a.(type) {
	case bool:
		xb, ok := b.(bool)
		return ok && xa == xb
	case string:
		xb, ok := b.(string)
		return ok && xa == xb
	default:
		return FormatPresetValue(a) == FormatPresetValue(b)
	}
}

// AppliesToOS reports whether r is active for targetOS.
// An empty r.TargetOS applies across all operating systems.
func (r DefaultRule) AppliesToOS(targetOS string) bool {
	want := strings.TrimSpace(r.TargetOS)
	if want == "" {
		return true
	}
	return strings.EqualFold(want, strings.TrimSpace(targetOS))
}

// DefaultPresetEnabled reports whether r is enabled by default for locale.
func DefaultPresetEnabled(r DefaultRule, locale string) bool {
	if r.DefaultOff {
		return false
	}
	if pfx := strings.ToLower(strings.TrimSpace(r.DefaultLocalePrefix)); pfx != "" {
		return strings.HasPrefix(strings.ToLower(strings.TrimSpace(locale)), pfx)
	}
	return true
}

// ResolvePresetEnabled returns the effective enabled state for r given user overrides prefs.
func ResolvePresetEnabled(r DefaultRule, prefs map[string]bool, locale string) bool {
	if prefs != nil {
		if v, ok := prefs[r.Key]; ok {
			return v
		}
	}
	return DefaultPresetEnabled(r, locale)
}

// BuildPresetItems filters rules for targetOS and evaluates effective enabled states for UI rendering.
func BuildPresetItems(rules []DefaultRule, targetOS, locale string, prefs map[string]bool) []PresetItem {
	return BuildPresetItemsWithDocs(rules, targetOS, locale, prefs, nil)
}

// BuildPresetItemsWithDocs builds UI-ready PresetItem views, reflecting actual on-disk scalar values
// from docs (keyed by rule.FileKey) when present and falling back to rule defaults otherwise.
func BuildPresetItemsWithDocs(
	rules []DefaultRule,
	targetOS, locale string,
	prefs map[string]bool,
	docs map[string]map[string]any,
) []PresetItem {
	out := make([]PresetItem, 0, len(rules))
	for _, r := range rules {
		if !r.AppliesToOS(targetOS) {
			continue
		}
		ctrl := r.EffectiveControl()
		defOn := DefaultPresetEnabled(r, locale)
		enabled := ResolvePresetEnabled(r, prefs, locale)
		defVal := ""
		curVal := ""
		if ctrl == PresetControlSelect || ctrl == PresetControlText {
			if defOn {
				defVal = FormatPresetValue(r.Value)
			}
			if enabled {
				curVal = FormatPresetValue(r.Value)
			}
		}
		if r.Kind == PresetKindScalar && docs != nil {
			if doc := docs[r.FileKey]; doc != nil {
				path := r.Path
				if len(path) == 0 {
					path = strings.Split(r.DotPath(), ".")
				}
				if diskVal, found, err := GetMapPath(doc, path); err == nil && found {
					if ctrl == PresetControlSelect || ctrl == PresetControlText {
						curVal = FormatPresetValue(diskVal)
						enabled = strings.TrimSpace(curVal) != ""
					} else {
						enabled = presetValuesEqual(diskVal, r.Value)
					}
				}
			}
		}
		var opts []PresetOption
		if ctrl == PresetControlSelect && len(r.Options) > 0 {
			opts = slices.Clone(r.Options)
		}
		out = append(out, PresetItem{
			Key:          r.Key,
			DisplayKey:   r.EffectiveDisplayKey(),
			Control:      ctrl,
			ValuePreview: r.ValuePreview,
			DefaultValue: defVal,
			Value:        curVal,
			Options:      opts,
			DescZH:       r.DescZH,
			DescEN:       r.DescEN,
			DefaultOn:    defOn,
			Enabled:      enabled,
		})
	}
	return out
}

// FormatWorkspaceKey normalizes workspaceDir according to targetOS and client path conventions.
func FormatWorkspaceKey(workspaceDir, targetOS string, useSlash, lowerOnWin bool) string {
	ws := strings.TrimSpace(workspaceDir)
	if ws == "" {
		return ""
	}
	isWin := strings.EqualFold(strings.TrimSpace(targetOS), "windows")
	if useSlash {
		s := strings.ReplaceAll(ws, `\`, "/")
		s = strings.TrimRight(s, "/")
		if len(s) == 2 && s[1] == ':' {
			s += "/"
		}
		return s
	}
	if isWin {
		s := strings.ReplaceAll(ws, "/", `\`)
		s = strings.TrimRight(s, `\`)
		if len(s) == 2 && s[1] == ':' {
			s += `\`
		}
		if lowerOnWin {
			s = strings.ToLower(s)
		}
		return s
	}
	return filepath.Clean(ws)
}

func sameWorkspacePath(a, b, targetOS string) bool {
	if strings.EqualFold(strings.TrimSpace(targetOS), "windows") {
		na := strings.ToLower(strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(a), "/", `\`), `\`))
		nb := strings.ToLower(strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(b), "/", `\`), `\`))
		return na != "" && na == nb
	}
	return strings.TrimSpace(a) == strings.TrimSpace(b)
}

func cloneStringSlice(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func addManagedToken(list []string, tok string) []string {
	if tok == "" || slices.Contains(list, tok) {
		return list
	}
	return append(list, tok)
}

func removeManagedToken(list []string, tok string) []string {
	out := make([]string, 0, len(list))
	for _, s := range list {
		if s != tok {
			out = append(out, s)
		}
	}
	return out
}

func syncScalarField(doc map[string]any, path []string, val any, explicit bool) (applied, created bool, err error) {
	if !explicit {
		ok, sErr := SetMapPathIfAbsent(doc, path, val)
		return ok, ok, sErr
	}
	curVal, existed, gErr := GetMapPath(doc, path)
	if gErr != nil {
		return false, false, gErr
	}
	if !existed {
		if sErr := SetMapPath(doc, path, val); sErr != nil {
			return false, false, sErr
		}
		return true, true, nil
	}
	if !presetValuesEqual(curVal, val) {
		if sErr := SetMapPath(doc, path, val); sErr != nil {
			return false, false, sErr
		}
		return true, false, nil
	}
	return false, false, nil
}

func retractScalarField(doc map[string]any, path []string, expected any, token string, explicit bool, managed []string) (bool, []string) {
	if slices.Contains(managed, token) {
		return DeleteMapPath(doc, path), removeManagedToken(managed, token)
	}
	if explicit {
		if curVal, existed, gErr := GetMapPath(doc, path); gErr == nil && existed && presetValuesEqual(curVal, expected) {
			return DeleteMapPath(doc, path), managed
		}
	}
	return false, managed
}

// SyncPresetsInMap applies enabled rules (Set-if-Absent / deduped workspace append) and retracts
// disabled rules that were previously written by agent-onboard (tracked in opts.Managed),
// never overwriting or deleting pre-existing user-authored fields.
func SyncPresetsInMap(
	doc map[string]any,
	rules []DefaultRule,
	fileKey string,
	opts PresetSyncOptions,
) (PresetSyncResult, error) {
	managed := cloneStringSlice(opts.Managed)
	res := PresetSyncResult{Managed: managed}
	if doc == nil {
		return res, nil
	}
	for _, rule := range ActiveDefaultRules(rules, fileKey, opts.TargetOS) {
		enabled := ResolvePresetEnabled(rule, opts.Prefs, opts.Locale)
		switch rule.Kind {
		case PresetKindWorkspaceMap:
			if len(rule.Path) < 2 {
				continue
			}
			parentKey, leafKey := rule.Path[0], rule.Path[len(rule.Path)-1]
			prefix := rule.Key + ":"
			if enabled {
				wsKey := FormatWorkspaceKey(opts.WorkspaceDir, opts.TargetOS, rule.WorkspaceSlash, rule.WorkspaceLowerWin)
				if wsKey == "" {
					continue
				}
				actualKey := wsKey
				if projMap, ok := doc[parentKey].(map[string]any); ok {
					for existingKey := range projMap {
						if sameWorkspacePath(existingKey, wsKey, opts.TargetOS) {
							actualKey = existingKey
							break
						}
					}
				}
				fullPath := []string{parentKey, actualKey, leafKey}
				applied, err := SetMapPathIfAbsent(doc, fullPath, rule.Value)
				if err != nil {
					return res, err
				}
				if applied {
					res.Modified = true
					res.Applied = append(res.Applied, rule.Key)
					res.CreatedPaths = append(res.CreatedPaths, fullPath)
					managed = addManagedToken(managed, prefix+actualKey)
				}
			} else {
				var matched []string
				for _, tok := range managed {
					if strings.HasPrefix(tok, prefix) {
						matched = append(matched, tok)
					}
				}
				for _, tok := range matched {
					wsKey := strings.TrimPrefix(tok, prefix)
					if DeleteMapPath(doc, []string{parentKey, wsKey, leafKey}) {
						res.Modified = true
					}
					managed = removeManagedToken(managed, tok)
				}
			}

		case PresetKindWorkspaceArr:
			path := rule.Path
			if len(path) == 0 {
				path = []string{rule.Key}
			}
			prefix := rule.Key + ":"
			if enabled {
				wsVal := FormatWorkspaceKey(opts.WorkspaceDir, opts.TargetOS, rule.WorkspaceSlash, rule.WorkspaceLowerWin)
				if wsVal == "" {
					continue
				}
				rawVal, existed, err := GetMapPath(doc, path)
				if err != nil {
					return res, err
				}
				var items []string
				if existed && rawVal != nil {
					switch list := rawVal.(type) {
					case []string:
						items = append(items, list...)
					case []any:
						for _, it := range list {
							if s, ok := it.(string); ok {
								items = append(items, s)
							}
						}
					default:
						continue
					}
				}
				found := false
				for _, it := range items {
					if sameWorkspacePath(it, wsVal, opts.TargetOS) {
						found = true
						break
					}
				}
				if !found {
					items = append(items, wsVal)
					if err := SetMapPath(doc, path, items); err != nil {
						return res, err
					}
					res.Modified = true
					res.Applied = append(res.Applied, rule.Key)
					if !existed {
						res.CreatedPaths = append(res.CreatedPaths, append([]string(nil), path...))
					}
					managed = addManagedToken(managed, prefix+wsVal)
				}
			} else {
				var matched []string
				for _, tok := range managed {
					if strings.HasPrefix(tok, prefix) {
						matched = append(matched, tok)
					}
				}
				if len(matched) == 0 {
					continue
				}
				rawVal, existed, err := GetMapPath(doc, path)
				if err == nil && existed && rawVal != nil {
					var items []string
					switch list := rawVal.(type) {
					case []string:
						items = append(items, list...)
					case []any:
						for _, it := range list {
							if s, ok := it.(string); ok {
								items = append(items, s)
							}
						}
					}
					filtered := make([]string, 0, len(items))
					removedAny := false
					for _, it := range items {
						drop := false
						for _, tok := range matched {
							if sameWorkspacePath(it, strings.TrimPrefix(tok, prefix), opts.TargetOS) {
								drop = true
								break
							}
						}
						if drop {
							removedAny = true
							continue
						}
						filtered = append(filtered, it)
					}
					if removedAny {
						if len(filtered) == 0 {
							DeleteMapPath(doc, path)
						} else {
							_ = SetMapPath(doc, path, filtered)
						}
						res.Modified = true
					}
				}
				for _, tok := range matched {
					managed = removeManagedToken(managed, tok)
				}
			}

		default: // PresetKindScalar
			path := rule.Path
			if len(path) == 0 {
				path = strings.Split(rule.DotPath(), ".")
			}
			ctrl := rule.EffectiveControl()
			if (ctrl == PresetControlSelect || ctrl == PresetControlText) && opts.Explicit && opts.Values != nil {
				if rawVal, hasVal := opts.Values[rule.Key]; hasVal {
					parsed, empty, pErr := ParsePresetValue(rule, rawVal)
					if pErr != nil {
						return res, pErr
					}
					if empty {
						if DeleteMapPath(doc, path) {
							res.Modified = true
						}
						managed = removeManagedToken(managed, rule.Key)
					} else {
						applied, created, aErr := syncScalarField(doc, path, parsed, true)
						if aErr != nil {
							return res, aErr
						}
						if applied {
							res.Modified = true
							res.Applied = append(res.Applied, rule.Key)
							if created {
								res.CreatedPaths = append(res.CreatedPaths, append([]string(nil), path...))
								managed = addManagedToken(managed, rule.Key)
							}
						}
					}
					continue
				}
			}
			if enabled {
				applied, created, err := syncScalarField(doc, path, rule.Value, opts.Explicit)
				if err != nil {
					return res, err
				}
				if created {
					res.CreatedPaths = append(res.CreatedPaths, append([]string(nil), path...))
					managed = addManagedToken(managed, rule.Key)
				}
				extraApplied := false
				if len(rule.ExtraFields) > 0 {
					extraKeys := make([]string, 0, len(rule.ExtraFields))
					for ek := range rule.ExtraFields {
						extraKeys = append(extraKeys, ek)
					}
					slices.Sort(extraKeys)
					for _, ek := range extraKeys {
						ep := []string{ek}
						ea, ec, eErr := syncScalarField(doc, ep, rule.ExtraFields[ek], opts.Explicit)
						if eErr != nil {
							return res, eErr
						}
						if ec {
							res.CreatedPaths = append(res.CreatedPaths, ep)
							managed = addManagedToken(managed, rule.Key+"+"+ek)
						}
						if ea {
							extraApplied = true
						}
					}
				}
				if applied || extraApplied {
					res.Modified = true
					res.Applied = append(res.Applied, rule.Key)
				}
			} else {
				var deleted bool
				deleted, managed = retractScalarField(doc, path, rule.Value, rule.Key, opts.Explicit, managed)
				if deleted {
					res.Modified = true
				}
				if len(rule.ExtraFields) > 0 {
					extraKeys := make([]string, 0, len(rule.ExtraFields))
					for ek := range rule.ExtraFields {
						extraKeys = append(extraKeys, ek)
					}
					slices.Sort(extraKeys)
					for _, ek := range extraKeys {
						var ed bool
						ed, managed = retractScalarField(doc, []string{ek}, rule.ExtraFields[ek], rule.Key+"+"+ek, opts.Explicit, managed)
						if ed {
							res.Modified = true
						}
					}
				}
			}
		}
	}
	res.Managed = managed
	return res, nil
}

// PreviewDefaultRules evaluates active rules for targetOS using isAlreadySet
// and produces deterministic DefaultPreview items for confirmation UIs.
func PreviewDefaultRules(
	rules []DefaultRule,
	targetOS string,
	isAlreadySet func(rule DefaultRule) (bool, error),
) ([]DefaultPreview, error) {
	var out []DefaultPreview
	for _, rule := range rules {
		if !rule.AppliesToOS(targetOS) {
			continue
		}
		if strings.TrimSpace(rule.ApplyLabel) == "" && strings.TrimSpace(rule.KeptLabel) == "" {
			continue
		}
		alreadySet := false
		if isAlreadySet != nil {
			var err error
			alreadySet, err = isAlreadySet(rule)
			if err != nil {
				return nil, err
			}
		}
		label := rule.ApplyLabel
		if alreadySet {
			label = rule.KeptLabel
		}
		out = append(out, DefaultPreview{
			Key:        rule.Key,
			Label:      label,
			AlreadySet: alreadySet,
			Tier:       rule.Tier,
		})
	}
	return out, nil
}

// ActiveDefaultRules filters rules to those active for fileKey and targetOS.
func ActiveDefaultRules(rules []DefaultRule, fileKey, targetOS string) []DefaultRule {
	var active []DefaultRule
	for _, rule := range rules {
		if rule.FileKey == fileKey && rule.AppliesToOS(targetOS) {
			active = append(active, rule)
		}
	}
	return active
}

// CollectWrapUpNotes returns all non-empty WrapUpNotes for rules whose Key appears in applied,
// preserving rule declaration order.
func CollectWrapUpNotes(rules []DefaultRule, applied []string) []string {
	if len(rules) == 0 || len(applied) == 0 {
		return nil
	}
	appliedSet := make(map[string]struct{}, len(applied))
	for _, k := range applied {
		appliedSet[k] = struct{}{}
	}
	var notes []string
	for _, rule := range rules {
		if _, ok := appliedSet[rule.Key]; ok && strings.TrimSpace(rule.WrapUpNote) != "" {
			notes = append(notes, rule.WrapUpNote)
		}
	}
	return notes
}
