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

type PathMasker struct {
	rules         []PathRule
	caseSensitive bool
}

func NewPathMasker(opts PathMaskerOptions) *PathMasker {
	var raw []PathRule
	add := func(p, ph string) {
		if p = strings.TrimSpace(p); len(p) >= 3 {
			raw = append(raw, PathRule{Path: filepath.Clean(p), Placeholder: ph})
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

	var compiled []PathRule
	seen := map[string]struct{}{}
	for _, r := range raw {
		win := strings.TrimRight(strings.ReplaceAll(r.Path, "/", `\`), `\`)
		fwd := strings.TrimRight(strings.ReplaceAll(r.Path, `\`, "/"), "/")
		for _, v := range []string{strings.ReplaceAll(win, `\`, `\\`), win, fwd} {
			if len(v) < 3 {
				continue
			}
			key := v
			if !opts.CaseSensitive {
				key = strings.ToLower(v)
			}
			if _, dup := seen[key]; !dup {
				seen[key] = struct{}{}
				compiled = append(compiled, PathRule{Path: v, Placeholder: r.Placeholder})
			}
		}
	}
	sort.Slice(compiled, func(i, j int) bool { return len(compiled[i].Path) > len(compiled[j].Path) })
	return &PathMasker{rules: compiled, caseSensitive: opts.CaseSensitive}
}

func (m *PathMasker) Mask(s string) string {
	if m == nil || s == "" || len(m.rules) == 0 {
		return s
	}
	out := s
	for _, r := range m.rules {
		if m.caseSensitive {
			out = strings.ReplaceAll(out, r.Path, r.Placeholder)
			continue
		}
		lowerOut, lowerPat := strings.ToLower(out), strings.ToLower(r.Path)
		if !strings.Contains(lowerOut, lowerPat) {
			continue
		}
		var b strings.Builder
		for i := 0; ; {
			idx := strings.Index(lowerOut[i:], lowerPat)
			if idx < 0 {
				b.WriteString(out[i:])
				break
			}
			b.WriteString(out[i : i+idx])
			b.WriteString(r.Placeholder)
			i += idx + len(r.Path)
		}
		out = b.String()
	}
	return out
}
