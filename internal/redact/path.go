package redact

import (
	"path/filepath"
	"sort"
	"strings"
)

const (
	PlaceholderHome         = "<HOME>"
	PlaceholderAppHome      = "<APPHOME>"
	PlaceholderTemp         = "<TEMP>"
	PlaceholderLocalAppData = "<LOCALAPPDATA>"
	PlaceholderAppData      = "<APPDATA>"
	PlaceholderAgentHome    = "<AGENT_HOME>"
)

type PathRule struct {
	Path        string
	Placeholder string
}

type PathMaskerOptions struct {
	UserHome      string
	AppHome       string
	TempDir       string
	LocalAppData  string
	AppData       string
	AgentHomes    []string
	ExtraRules    []PathRule
	CaseSensitive bool
}

type compiledRule struct {
	pattern     string
	placeholder string
}

type PathMasker struct {
	rules         []compiledRule
	caseSensitive bool
}

func NewPathMasker(opts PathMaskerOptions) *PathMasker {
	var rawRules []PathRule
	add := func(p, ph string) {
		p = strings.TrimSpace(p)
		if len(p) >= 3 {
			rawRules = append(rawRules, PathRule{Path: filepath.Clean(p), Placeholder: ph})
		}
	}
	for _, ah := range opts.AgentHomes {
		add(ah, PlaceholderAgentHome)
	}
	add(opts.AppHome, PlaceholderAppHome)
	add(opts.LocalAppData, PlaceholderLocalAppData)
	add(opts.AppData, PlaceholderAppData)
	add(opts.UserHome, PlaceholderHome)
	add(opts.TempDir, PlaceholderTemp)
	for _, er := range opts.ExtraRules {
		add(er.Path, er.Placeholder)
	}

	var compiled []compiledRule
	seen := map[string]struct{}{}
	for _, r := range rawRules {
		winSlash := strings.TrimRight(strings.ReplaceAll(r.Path, "/", `\`), `\`)
		fwdSlash := strings.TrimRight(strings.ReplaceAll(r.Path, `\`, "/"), "/")
		escapedWin := strings.ReplaceAll(winSlash, `\`, `\\`)
		for _, variant := range []string{escapedWin, winSlash, fwdSlash} {
			if len(variant) < 3 {
				continue
			}
			key := variant
			if !opts.CaseSensitive {
				key = strings.ToLower(variant)
			}
			if _, dup := seen[key]; !dup {
				seen[key] = struct{}{}
				compiled = append(compiled, compiledRule{pattern: variant, placeholder: r.Placeholder})
			}
		}
	}
	sort.Slice(compiled, func(i, j int) bool {
		return len(compiled[i].pattern) > len(compiled[j].pattern)
	})
	return &PathMasker{rules: compiled, caseSensitive: opts.CaseSensitive}
}

func (m *PathMasker) Mask(s string) string {
	if m == nil || s == "" || len(m.rules) == 0 {
		return s
	}
	out := s
	for _, r := range m.rules {
		if m.caseSensitive {
			out = strings.ReplaceAll(out, r.pattern, r.placeholder)
		} else {
			out = replaceAllFold(out, r.pattern, r.placeholder)
		}
	}
	return out
}

func replaceAllFold(s, oldSub, newSub string) string {
	if oldSub == "" || len(s) < len(oldSub) {
		return s
	}
	lowerS := strings.ToLower(s)
	lowerOld := strings.ToLower(oldSub)
	if !strings.Contains(lowerS, lowerOld) {
		return s
	}
	var b strings.Builder
	i := 0
	for {
		idx := strings.Index(lowerS[i:], lowerOld)
		if idx < 0 {
			b.WriteString(s[i:])
			break
		}
		b.WriteString(s[i : i+idx])
		b.WriteString(newSub)
		i += idx + len(oldSub)
	}
	return b.String()
}
