package install

import (
	"cmp"
	"strconv"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/selfupdate"
)

type verTuple [3]uint64

func cmpTuple(a, b verTuple) int {
	for i := 0; i < 3; i++ {
		if c := cmp.Compare(a[i], b[i]); c != 0 {
			return c
		}
	}
	return 0
}

// MatchesNodeEngine reports whether nodeVersion (e.g. "v20.18.1" or "20.18.1")
// satisfies an npm engines.node SemVer range expression.
//
// Empty/unsupported expressions or unparseable versions fail open as (true, false).
// Prerelease Node builds (e.g. "-rc.1", "-nightly") are treated as non-matching (false, true).
func MatchesNodeEngine(expr, nodeVersion string) (matched bool, parseOK bool) {
	clauses, ok := parseEngineRange(expr)
	if !ok {
		return true, false
	}
	raw := strings.TrimSpace(nodeVersion)
	if strings.HasPrefix(raw, "V") {
		raw = "v" + raw[1:]
	}
	sv, err := selfupdate.ParseSemVer(raw)
	if err != nil {
		return true, false
	}
	if sv.IsPrerelease() {
		return false, true
	}
	target := verTuple{sv.Major, sv.Minor, sv.Patch}
	for _, clause := range clauses {
		allMatch := true
		for _, check := range clause {
			if !check(target) {
				allMatch = false
				break
			}
		}
		if allMatch {
			return true, true
		}
	}
	return false, true
}

func isValidNodeEngineExpr(expr string) bool {
	_, ok := parseEngineRange(expr)
	return ok
}

func parseEngineRange(expr string) ([][]func(verTuple) bool, bool) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil, false
	}
	rawClauses := strings.Split(expr, "||")
	clauses := make([][]func(verTuple) bool, 0, len(rawClauses))
	for _, raw := range rawClauses {
		clause, ok := parseEngineClause(strings.TrimSpace(raw))
		if !ok {
			return nil, false
		}
		clauses = append(clauses, clause)
	}
	return clauses, len(clauses) > 0
}

func splitCompactComparators(raw string) string {
	var b strings.Builder
	b.Grow(len(raw) + 4)
	isOpChar := func(c byte) bool {
		return c == '<' || c == '>' || c == '=' || c == '^' || c == '~'
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if i > 0 && isOpChar(c) {
			prev := raw[i-1]
			if !isOpChar(prev) && prev != ' ' && prev != '\t' && prev != '\n' && prev != '\r' && prev != ',' {
				b.WriteByte(' ')
			}
		}
		b.WriteByte(c)
	}
	return b.String()
}

func parseEngineClause(raw string) ([]func(verTuple) bool, bool) {
	if raw == "" {
		return nil, false
	}
	if parts := strings.Split(raw, " - "); len(parts) == 2 {
		lv, ln, lPre, okL := parsePartialTuple(parts[0])
		rv, rn, rPre, okR := parsePartialTuple(parts[1])
		if !okL || !okR {
			return nil, false
		}
		return []func(verTuple) bool{buildRangeCheck(">=", lv, ln, lPre), buildRangeCheck("<=", rv, rn, rPre)}, true
	} else if len(parts) > 2 {
		return nil, false
	}

	fields := strings.FieldsFunc(splitCompactComparators(raw), func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == ','
	})
	var checks []func(verTuple) bool
	for i := 0; i < len(fields); i++ {
		tok := fields[i]
		if (tok == ">=" || tok == "<=" || tok == ">" || tok == "<" || tok == "=" || tok == "^" || tok == "~") && i+1 < len(fields) {
			tok += fields[i+1]
			i++
		}
		op, rest := "", tok
		for _, prefix := range []string{">=", "<=", ">", "<", "=", "^", "~"} {
			if strings.HasPrefix(tok, prefix) {
				op, rest = prefix, strings.TrimSpace(tok[len(prefix):])
				break
			}
		}
		v, n, hasPre, ok := parsePartialTuple(rest)
		if !ok {
			return nil, false
		}
		checks = append(checks, buildRangeCheck(op, v, n, hasPre))
	}
	return checks, len(checks) > 0
}

func parsePartialTuple(raw string) (verTuple, int, bool, bool) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	if core, _, hasBuild := strings.Cut(s, "+"); hasBuild {
		s = core
	}
	hasPre := false
	if core, pre, foundPre := strings.Cut(s, "-"); foundPre {
		if strings.TrimSpace(pre) == "" {
			return verTuple{}, 0, false, false
		}
		s = core
		hasPre = true
	}
	if s == "" {
		return verTuple{}, 0, false, false
	}
	segs := strings.Split(s, ".")
	if len(segs) > 3 {
		return verTuple{}, 0, false, false
	}
	var v verTuple
	for i, seg := range segs {
		if seg == "*" || seg == "x" || seg == "X" {
			if hasPre {
				return verTuple{}, 0, false, false
			}
			for j := i + 1; j < len(segs); j++ {
				if segs[j] != "*" && segs[j] != "x" && segs[j] != "X" {
					return verTuple{}, 0, false, false
				}
			}
			return v, i, false, true
		}
		num, err := strconv.ParseUint(seg, 10, 64)
		if err != nil {
			return verTuple{}, 0, false, false
		}
		v[i] = num
	}
	return v, len(segs), hasPre, true
}

func buildRangeCheck(op string, v verTuple, parts int, hasPre bool) func(verTuple) bool {
	if parts == 0 {
		if op == "<" || op == ">" {
			return func(verTuple) bool { return false }
		}
		return func(verTuple) bool { return true }
	}
	nextMajor := verTuple{v[0] + 1, 0, 0}
	nextMinor := verTuple{v[0], v[1] + 1, 0}
	nextPatch := verTuple{v[0], v[1], v[2] + 1}
	switch op {
	case "", "=":
		if hasPre {
			// Target managed Node version is always a stable release; never equals a prerelease.
			return func(verTuple) bool { return false }
		}
		if parts == 1 {
			return func(t verTuple) bool { return cmpTuple(t, v) >= 0 && cmpTuple(t, nextMajor) < 0 }
		}
		if parts == 2 {
			return func(t verTuple) bool { return cmpTuple(t, v) >= 0 && cmpTuple(t, nextMinor) < 0 }
		}
		return func(t verTuple) bool { return cmpTuple(t, v) == 0 }
	case ">=":
		return func(t verTuple) bool { return cmpTuple(t, v) >= 0 }
	case ">":
		if hasPre {
			// Stable release T == V strictly satisfies T > V-pre.
			return func(t verTuple) bool { return cmpTuple(t, v) >= 0 }
		}
		if parts == 1 {
			return func(t verTuple) bool { return cmpTuple(t, nextMajor) >= 0 }
		}
		if parts == 2 {
			return func(t verTuple) bool { return cmpTuple(t, nextMinor) >= 0 }
		}
		return func(t verTuple) bool { return cmpTuple(t, v) > 0 }
	case "<=":
		if hasPre {
			// Stable release T == V is strictly greater than V-pre, so T <= V-pre requires T < V.
			return func(t verTuple) bool { return cmpTuple(t, v) < 0 }
		}
		if parts == 1 {
			return func(t verTuple) bool { return cmpTuple(t, nextMajor) < 0 }
		}
		if parts == 2 {
			return func(t verTuple) bool { return cmpTuple(t, nextMinor) < 0 }
		}
		return func(t verTuple) bool { return cmpTuple(t, v) <= 0 }
	case "<":
		return func(t verTuple) bool { return cmpTuple(t, v) < 0 }
	case "^":
		upper := nextMajor
		if v[0] == 0 {
			if parts >= 3 && v[1] == 0 {
				upper = nextPatch
			} else if parts >= 2 {
				upper = nextMinor
			}
		}
		return func(t verTuple) bool { return cmpTuple(t, v) >= 0 && cmpTuple(t, upper) < 0 }
	case "~":
		if parts == 1 {
			return func(t verTuple) bool { return cmpTuple(t, v) >= 0 && cmpTuple(t, nextMajor) < 0 }
		}
		return func(t verTuple) bool { return cmpTuple(t, v) >= 0 && cmpTuple(t, nextMinor) < 0 }
	default:
		return func(verTuple) bool { return true }
	}
}
