package install

import (
	"strconv"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/selfupdate"
)

// MatchesNodeEngine reports whether nodeVersion (e.g. "v20.18.1" or "20.18.1")
// satisfies an npm engines.node SemVer range expression.
//
// When expr is empty, nodeVersion cannot be parsed, or expr contains unsupported
// syntax, MatchesNodeEngine fails open and returns (true, false).
func MatchesNodeEngine(expr string, nodeVersion string) (matched bool, parseOK bool) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return true, false
	}
	target, ok := parseNodeEngineTarget(nodeVersion)
	if !ok {
		return true, false
	}
	clauses, ok := parseEngineRange(expr)
	if !ok {
		return true, false
	}
	for _, clause := range clauses {
		if clause.matches(target) {
			return true, true
		}
	}
	return false, true
}

func isValidNodeEngineExpr(expr string) bool {
	if strings.TrimSpace(expr) == "" {
		return false
	}
	_, ok := parseEngineRange(expr)
	return ok
}

func parseNodeEngineTarget(raw string) (selfupdate.SemVer, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return selfupdate.SemVer{}, false
	}
	if strings.HasPrefix(s, "V") {
		s = "v" + s[1:]
	}
	sv, err := selfupdate.ParseSemVer(s)
	if err != nil {
		return selfupdate.SemVer{}, false
	}
	return sv, true
}

type cmpOp int

const (
	opEQ cmpOp = iota
	opGT
	opGTE
	opLT
	opLTE
	opAny
)

type semverComparator struct {
	op  cmpOp
	ver selfupdate.SemVer
}

func (c semverComparator) matches(v selfupdate.SemVer) bool {
	switch c.op {
	case opAny:
		return true
	case opEQ:
		return v.Compare(c.ver) == 0
	case opGT:
		return v.Compare(c.ver) > 0
	case opGTE:
		return v.Compare(c.ver) >= 0
	case opLT:
		return v.Compare(c.ver) < 0
	case opLTE:
		return v.Compare(c.ver) <= 0
	default:
		return false
	}
}

type engineClause []semverComparator

func (c engineClause) matches(v selfupdate.SemVer) bool {
	for _, comp := range c {
		if !comp.matches(v) {
			return false
		}
	}
	return true
}

func parseEngineRange(expr string) ([]engineClause, bool) {
	rawClauses := strings.Split(expr, "||")
	clauses := make([]engineClause, 0, len(rawClauses))
	for _, raw := range rawClauses {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return nil, false
		}
		clause, ok := parseEngineClause(trimmed)
		if !ok {
			return nil, false
		}
		clauses = append(clauses, clause)
	}
	if len(clauses) == 0 {
		return nil, false
	}
	return clauses, true
}

func parseEngineClause(raw string) (engineClause, bool) {
	// Hyphen range: "A - B" (requires whitespace around '-' so prerelease hyphens are unaffected).
	if parts := strings.Split(raw, " - "); len(parts) == 2 {
		left, okL := parsePartialVersion(strings.TrimSpace(parts[0]))
		right, okR := parsePartialVersion(strings.TrimSpace(parts[1]))
		if !okL || !okR {
			return nil, false
		}
		var out engineClause
		out = append(out, expandComparator(">=", left)...)
		out = append(out, expandComparator("<=", right)...)
		return out, true
	} else if len(parts) > 2 {
		return nil, false
	}

	tokens := tokenizeClause(raw)
	if len(tokens) == 0 {
		return nil, false
	}

	var out engineClause
	for _, tok := range tokens {
		comps, ok := parseSingleComparator(tok)
		if !ok {
			return nil, false
		}
		out = append(out, comps...)
	}
	return out, true
}

func tokenizeClause(raw string) []string {
	// Split on whitespace and commas.
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == ','
	})
	if len(fields) == 0 {
		return nil
	}
	// Merge standalone operators (e.g. ">= 20.0.0" -> ">=20.0.0").
	var merged []string
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if isStandaloneOp(f) && i+1 < len(fields) {
			merged = append(merged, f+fields[i+1])
			i++
			continue
		}
		merged = append(merged, f)
	}
	return merged
}

func isStandaloneOp(s string) bool {
	switch s {
	case ">=", "<=", ">", "<", "=", "^", "~":
		return true
	default:
		return false
	}
}

type partialVersion struct {
	major      uint64
	minor      uint64
	patch      uint64
	hasMajor   bool
	hasMinor   bool
	hasPatch   bool
	prerelease string
}

func parseSingleComparator(tok string) ([]semverComparator, bool) {
	if tok == "" {
		return nil, false
	}
	if tok == "*" || tok == "x" || tok == "X" {
		return []semverComparator{{op: opAny}}, true
	}

	op := ""
	rest := tok
	for _, prefix := range []string{">=", "<=", ">", "<", "=", "^", "~"} {
		if strings.HasPrefix(tok, prefix) {
			op = prefix
			rest = strings.TrimSpace(tok[len(prefix):])
			break
		}
	}
	if rest == "" {
		return nil, false
	}
	pv, ok := parsePartialVersion(rest)
	if !ok {
		return nil, false
	}
	return expandComparator(op, pv), true
}

func parsePartialVersion(raw string) (partialVersion, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return partialVersion{}, false
	}
	if strings.HasPrefix(s, "v") || strings.HasPrefix(s, "V") {
		s = s[1:]
	}
	if s == "" {
		return partialVersion{}, false
	}

	// Strip optional build metadata (+...).
	if core, _, hasBuild := strings.Cut(s, "+"); hasBuild {
		s = core
	}
	core, pre, hasPre := strings.Cut(s, "-")
	if hasPre && strings.TrimSpace(pre) == "" {
		return partialVersion{}, false
	}

	parts := strings.Split(core, ".")
	if len(parts) == 0 || len(parts) > 3 {
		return partialVersion{}, false
	}

	var pv partialVersion
	for i, seg := range parts {
		if seg == "" {
			return partialVersion{}, false
		}
		if seg == "*" || seg == "x" || seg == "X" {
			// Wildcard terminates concrete precision; any further segments must also be wildcards.
			for j := i + 1; j < len(parts); j++ {
				if parts[j] != "*" && parts[j] != "x" && parts[j] != "X" {
					return partialVersion{}, false
				}
			}
			if hasPre {
				return partialVersion{}, false
			}
			return pv, true
		}
		num, err := parseStrictUint(seg)
		if err != nil {
			return partialVersion{}, false
		}
		switch i {
		case 0:
			pv.major = num
			pv.hasMajor = true
		case 1:
			pv.minor = num
			pv.hasMinor = true
		case 2:
			pv.patch = num
			pv.hasPatch = true
		}
	}

	if hasPre {
		if !pv.hasPatch {
			return partialVersion{}, false
		}
		// Validate prerelease via selfupdate.ParseSemVer to stay strictly aligned.
		if _, err := selfupdate.ParseSemVer(core + "-" + pre); err != nil {
			return partialVersion{}, false
		}
		pv.prerelease = pre
	}
	return pv, true
}

func parseStrictUint(seg string) (uint64, error) {
	if seg == "" {
		return 0, strconv.ErrSyntax
	}
	for i := 0; i < len(seg); i++ {
		if seg[i] < '0' || seg[i] > '9' {
			return 0, strconv.ErrSyntax
		}
	}
	return strconv.ParseUint(seg, 10, 64)
}

func exclusiveUpper(major, minor, patch uint64) semverComparator {
	// Using prerelease "0" ensures e.g. "<21.0.0" also excludes "21.0.0-rc.1"
	// while still accepting "20.99.99".
	return semverComparator{
		op:  opLT,
		ver: selfupdate.SemVer{Major: major, Minor: minor, Patch: patch, Prerelease: "0"},
	}
}

func expandComparator(op string, pv partialVersion) []semverComparator {
	if !pv.hasMajor {
		return []semverComparator{{op: opAny}}
	}

	lower := selfupdate.SemVer{
		Major:      pv.major,
		Minor:      pv.minor,
		Patch:      pv.patch,
		Prerelease: pv.prerelease,
	}

	switch op {
	case "", "=":
		if !pv.hasMinor {
			return []semverComparator{
				{op: opGTE, ver: selfupdate.SemVer{Major: pv.major}},
				exclusiveUpper(pv.major+1, 0, 0),
			}
		}
		if !pv.hasPatch {
			return []semverComparator{
				{op: opGTE, ver: selfupdate.SemVer{Major: pv.major, Minor: pv.minor}},
				exclusiveUpper(pv.major, pv.minor+1, 0),
			}
		}
		return []semverComparator{{op: opEQ, ver: lower}}

	case ">=":
		return []semverComparator{{op: opGTE, ver: lower}}

	case ">":
		if !pv.hasMinor {
			return []semverComparator{{op: opGTE, ver: selfupdate.SemVer{Major: pv.major + 1}}}
		}
		if !pv.hasPatch {
			return []semverComparator{{op: opGTE, ver: selfupdate.SemVer{Major: pv.major, Minor: pv.minor + 1}}}
		}
		return []semverComparator{{op: opGT, ver: lower}}

	case "<=":
		if !pv.hasMinor {
			return []semverComparator{exclusiveUpper(pv.major+1, 0, 0)}
		}
		if !pv.hasPatch {
			return []semverComparator{exclusiveUpper(pv.major, pv.minor+1, 0)}
		}
		return []semverComparator{{op: opLTE, ver: lower}}

	case "<":
		if pv.prerelease == "" {
			return []semverComparator{exclusiveUpper(pv.major, pv.minor, pv.patch)}
		}
		return []semverComparator{{op: opLT, ver: lower}}

	case "~":
		if !pv.hasMinor {
			return []semverComparator{
				{op: opGTE, ver: selfupdate.SemVer{Major: pv.major}},
				exclusiveUpper(pv.major+1, 0, 0),
			}
		}
		return []semverComparator{
			{op: opGTE, ver: lower},
			exclusiveUpper(pv.major, pv.minor+1, 0),
		}

	case "^":
		if !pv.hasMinor {
			return []semverComparator{
				{op: opGTE, ver: selfupdate.SemVer{Major: pv.major}},
				exclusiveUpper(pv.major+1, 0, 0),
			}
		}
		if !pv.hasPatch {
			if pv.major == 0 {
				return []semverComparator{
					{op: opGTE, ver: selfupdate.SemVer{Major: 0, Minor: pv.minor}},
					exclusiveUpper(0, pv.minor+1, 0),
				}
			}
			return []semverComparator{
				{op: opGTE, ver: selfupdate.SemVer{Major: pv.major, Minor: pv.minor}},
				exclusiveUpper(pv.major+1, 0, 0),
			}
		}
		if pv.major > 0 {
			return []semverComparator{
				{op: opGTE, ver: lower},
				exclusiveUpper(pv.major+1, 0, 0),
			}
		}
		if pv.minor > 0 {
			return []semverComparator{
				{op: opGTE, ver: lower},
				exclusiveUpper(0, pv.minor+1, 0),
			}
		}
		return []semverComparator{
			{op: opGTE, ver: lower},
			exclusiveUpper(0, 0, pv.patch+1),
		}
	}

	return []semverComparator{{op: opAny}}
}
