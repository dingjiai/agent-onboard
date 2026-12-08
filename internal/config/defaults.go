package config

import "strings"

// DefaultRule declaratively specifies an out-of-box Set-if-Absent default setting
// so PreviewDefaults, PatchTOML/ApplyJSONPatch, Manifest v2 tracking, surgical
// Restore, and post-onboarding WrapUpHints derive from a single table.
type DefaultRule struct {
	Key        string
	FileKey    string
	Path       []string
	Value      any
	Tier       int
	TargetOS   string
	ApplyLabel string
	KeptLabel  string
	WrapUpNote string
}

// DotPath returns the dotted path representation of r.Path (or r.Key when Path is empty).
func (r DefaultRule) DotPath() string {
	if len(r.Path) == 0 {
		return r.Key
	}
	return strings.Join(r.Path, ".")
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

// BuildDefaultOps filters rules to those active for fileKey and targetOS.
func BuildDefaultOps(rules []DefaultRule, fileKey, targetOS string) []DefaultRule {
	var active []DefaultRule
	for _, rule := range rules {
		if rule.FileKey == fileKey && rule.AppliesToOS(targetOS) {
			active = append(active, rule)
		}
	}
	return active
}

// BuildDefaultTOMLOps converts active DefaultRules for (fileKey, targetOS) into PolicySetIfAbsent TOMLPatchOps.
func BuildDefaultTOMLOps(rules []DefaultRule, fileKey, targetOS string) []TOMLPatchOp {
	active := BuildDefaultOps(rules, fileKey, targetOS)
	if len(active) == 0 {
		return nil
	}
	ops := make([]TOMLPatchOp, 0, len(active))
	for _, rule := range active {
		ops = append(ops, TOMLPatchOp{
			Path:       append([]string(nil), rule.Path...),
			DotPath:    rule.DotPath(),
			DefaultKey: rule.Key,
			Policy:     PolicySetIfAbsent,
			Value:      rule.Value,
		})
	}
	return ops
}

// BuildDefaultJSONOps converts active DefaultRules for (fileKey, targetOS) into PolicySetIfAbsent JSONPatchOps.
func BuildDefaultJSONOps(rules []DefaultRule, fileKey, targetOS string) []JSONPatchOp {
	active := BuildDefaultOps(rules, fileKey, targetOS)
	if len(active) == 0 {
		return nil
	}
	ops := make([]JSONPatchOp, 0, len(active))
	for _, rule := range active {
		ops = append(ops, JSONPatchOp{
			Path:       rule.DotPath(),
			DefaultKey: rule.Key,
			Policy:     PolicySetIfAbsent,
			Value:      rule.Value,
		})
	}
	return ops
}

// CollectWrapUpNotes returns all non-empty WrapUpNotes for rules whose Key appears in applied,
// preserving rule declaration order without truncating multiple applied defaults.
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
