package config

import (
	"path/filepath"
	"slices"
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

// DefaultRule declaratively specifies an out-of-box Set-if-Absent default or toggleable preset
// so PreviewDefaults, Write, ApplyPresets, and GUI advanced options derive from a single table.
type DefaultRule struct {
	Key               string
	DisplayKey        string
	FileKey           string
	Path              []string
	Value             any
	ExtraFields       map[string]any
	Kind              PresetKind
	WorkspaceSlash    bool
	WorkspaceLowerWin bool
	DefaultOffEn      bool
	ValuePreview      string
	DescZH            string
	DescEN            string
	Tier              int
	TargetOS          string
	ApplyLabel        string
	KeptLabel         string
	WrapUpNote        string
}

// PresetItem is the secret-free, UI-ready view of a single toggleable preset rule.
type PresetItem struct {
	Key          string `json:"key"`
	DisplayKey   string `json:"display_key"`
	ValuePreview string `json:"value_preview"`
	DescZH       string `json:"desc_zh"`
	DescEN       string `json:"desc_en"`
	DefaultOn    bool   `json:"default_on"`
	Enabled      bool   `json:"enabled"`
}

// PresetSyncOptions controls centralized preset application and retraction on a config map.
type PresetSyncOptions struct {
	TargetOS     string
	Locale       string
	WorkspaceDir string
	Prefs        map[string]bool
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

// AppliesToOS reports whether r is active for targetOS.
// An empty r.TargetOS applies across all operating systems.
func (r DefaultRule) AppliesToOS(targetOS string) bool {
	want := strings.TrimSpace(r.TargetOS)
	if want == "" {
		return true
	}
	return strings.EqualFold(want, strings.TrimSpace(targetOS))
}

// DefaultPresetEnabled reports whether r is checked by default for locale.
func DefaultPresetEnabled(r DefaultRule, locale string) bool {
	loc := strings.TrimSpace(locale)
	if loc == "" {
		loc = i18n.Current()
	}
	if r.DefaultOffEn && strings.EqualFold(loc, "en") {
		return false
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
	out := make([]PresetItem, 0, len(rules))
	for _, r := range rules {
		if !r.AppliesToOS(targetOS) {
			continue
		}
		defOn := DefaultPresetEnabled(r, locale)
		enabled := defOn
		if prefs != nil {
			if v, ok := prefs[r.Key]; ok {
				enabled = v
			}
		}
		out = append(out, PresetItem{
			Key:          r.Key,
			DisplayKey:   r.EffectiveDisplayKey(),
			ValuePreview: r.ValuePreview,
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
			if enabled {
				applied, err := SetMapPathIfAbsent(doc, path, rule.Value)
				if err != nil {
					return res, err
				}
				if applied {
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
						ev := rule.ExtraFields[ek]
						ep := []string{ek}
						ea, eErr := SetMapPathIfAbsent(doc, ep, ev)
						if eErr != nil {
							return res, eErr
						}
						if ea {
							extraApplied = true
							res.CreatedPaths = append(res.CreatedPaths, ep)
							managed = addManagedToken(managed, rule.Key+"+"+ek)
						}
					}
				}
				if applied || extraApplied {
					res.Modified = true
					res.Applied = append(res.Applied, rule.Key)
				}
			} else {
				if slices.Contains(managed, rule.Key) {
					if DeleteMapPath(doc, path) {
						res.Modified = true
					}
					managed = removeManagedToken(managed, rule.Key)
				}
				if len(rule.ExtraFields) > 0 {
					extraKeys := make([]string, 0, len(rule.ExtraFields))
					for ek := range rule.ExtraFields {
						extraKeys = append(extraKeys, ek)
					}
					slices.Sort(extraKeys)
					for _, ek := range extraKeys {
						tok := rule.Key + "+" + ek
						if slices.Contains(managed, tok) {
							if DeleteMapPath(doc, []string{ek}) {
								res.Modified = true
							}
							managed = removeManagedToken(managed, tok)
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
