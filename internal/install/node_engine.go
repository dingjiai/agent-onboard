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

func parseEngineClause(raw string) ([]func(verTuple) bool, bool) {
	if raw == "" {
		return nil, false
	}
	if parts := strings.Split(raw, " - "); len(parts) == 2 {
		lv, ln, okL := parsePartialTuple(parts[0])
		rv, rn, okR := parsePartialTuple(parts[1])
		if !okL || !okR {
			return nil, false
		}
		return []func(verTuple) bool{buildRangeCheck(">=", lv, ln), buildRangeCheck("<=", rv, rn)}, true
	} else if len(parts) > 2 {
		return nil, false
	}

	fields := strings.FieldsFunc(raw, func(r rune) bool {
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
		v, n, ok := parsePartialTuple(rest)
		if !ok {
			return nil, false
		}
		checks = append(checks, buildRangeCheck(op, v, n))
	}
	return checks, len(checks) > 0
}

func parsePartialTuple(raw string) (verTuple, int, bool) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	if core, _, hasBuild := strings.Cut(s, "+"); hasBuild {
		s = core
	}
	if s == "" || strings.Contains(s, "-") {
		return verTuple{}, 0, false
	}
	segs := strings.Split(s, ".")
	if len(segs) > 3 {
		return verTuple{}, 0, false
	}
	var v verTuple
	for i, seg := range segs {
		if seg == "*" || seg == "x" || seg == "X" {
			for j := i + 1; j < len(segs); j++ {
				if segs[j] != "*" && segs[j] != "x" && segs[j] != "X" {
					return verTuple{}, 0, false
				}
			}
			return v, i, true
		}
		num, err := strconv.ParseUint(seg, 10, 64)
		if err != nil {
			return verTuple{}, 0, false
		}
		v[i] = num
	}
	return v, len(segs), true
}

func buildRangeCheck(op string, v verTuple, parts int) func(verTuple) bool {
	if parts == 0 {
		return func(verTuple) bool { return true }
	}
	nextMajor := verTuple{v[0] + 1, 0, 0}
	nextMinor := verTuple{v[0], v[1] + 1, 0}
	switch op {
	case "", "=":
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
		if parts == 1 {
			return func(t verTuple) bool { return cmpTuple(t, nextMajor) >= 0 }
		}
		if parts == 2 {
			return func(t verTuple) bool { return cmpTuple(t, nextMinor) >= 0 }
		}
		return func(t verTuple) bool { return cmpTuple(t, v) > 0 }
	case "<=":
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
		return func(t verTuple) bool { return cmpTuple(t, v) >= 0 && cmpTuple(t, nextMajor) < 0 }
	case "~":
		if parts == 1 {
			return func(t verTuple) bool { return cmpTuple(t, v) >= 0 && cmpTuple(t, nextMajor) < 0 }
		}
		return func(t verTuple) bool { return cmpTuple(t, v) >= 0 && cmpTuple(t, nextMinor) < 0 }
	default:
		return func(verTuple) bool { return true }
	}
}
