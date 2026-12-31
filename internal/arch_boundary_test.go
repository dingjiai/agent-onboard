package internal_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const modulePrefix = "github.com/dingjiai/agent-onboard/"

type boundaryRule struct {
	id           string
	packages     []string
	excludeFiles []string
	forbidden    []string
}

type transitiveRule struct {
	id        string
	packages  []string
	forbidden []string
}

var siblingPackages = []string{
	"internal/inspect",
	"internal/setup",
	"internal/cfgflow",
	"internal/netprobe",
	"internal/launch",
}

func architectureRules() []boundaryRule {
	rules := make([]boundaryRule, 0, len(siblingPackages)+7)

	// R1: The 5 orthogonal sibling packages must never import each other.
	for _, pkg := range siblingPackages {
		var others []string
		for _, other := range siblingPackages {
			if other != pkg {
				others = append(others, modulePrefix+other)
			}
		}
		rules = append(rules, boundaryRule{
			id:        "R1-sibling-isolation",
			packages:  []string{pkg},
			forbidden: others,
		})
	}

	rules = append(rules,
		// R2: setup must never touch user config, profile vault, provider, or verify.
		boundaryRule{
			id:       "R2-setup-no-config-or-probe",
			packages: []string{"internal/setup"},
			forbidden: []string{
				modulePrefix + "internal/config",
				modulePrefix + "internal/profile",
				modulePrefix + "internal/provider",
				modulePrefix + "internal/verify",
			},
		},
		// R3: cfgflow and agent config/platform layers must remain 100% offline with zero network or installer imports.
		boundaryRule{
			id: "R3-cfgflow-offline-only",
			packages: []string{
				"internal/cfgflow",
				"internal/agents/codex",
				"internal/agents/claude",
				"internal/agents/antigravity",
			},
			excludeFiles: []string{"adapter.go", "app_adapter.go"},
			forbidden: []string{
				"net/http",
				modulePrefix + "internal/netutil",
				modulePrefix + "internal/provider",
				modulePrefix + "internal/verify",
				modulePrefix + "internal/install",
				modulePrefix + "internal/install/msstore",
			},
		},
		// R4: netprobe must remain pure in-memory with zero install or state writes.
		boundaryRule{
			id:       "R4-netprobe-no-install-or-state",
			packages: []string{"internal/netprobe"},
			forbidden: []string{
				modulePrefix + "internal/install",
				modulePrefix + "internal/install/msstore",
				modulePrefix + "internal/state",
			},
		},
		// R5: launch must remain a pure process launcher with zero config/key/HTTP dependencies.
		boundaryRule{
			id:       "R5-launch-pure-launcher",
			packages: []string{"internal/launch"},
			forbidden: []string{
				"net/http",
				modulePrefix + "internal/config",
				modulePrefix + "internal/profile",
				modulePrefix + "internal/provider",
				modulePrefix + "internal/verify",
			},
		},
		// R6: Pure cross-platform core packages must never import Windows APIs or os/exec.
		boundaryRule{
			id: "R6-core-cross-platform",
			packages: []string{
				"internal/catalog",
				"internal/config",
				"internal/profile",
				"internal/provider",
				"internal/verify",
				"internal/redact",
				"internal/i18n",
			},
			forbidden: []string{
				"golang.org/x/sys/windows",
				"golang.org/x/sys/windows/registry",
				"os/exec",
			},
		},
		// R7: internal/agent contract layer must never import upward into orchestrators, UIs, sibling flows, or concrete adapters.
		boundaryRule{
			id:       "R7-agent-no-upward-imports",
			packages: []string{"internal/agent"},
			forbidden: []string{
				modulePrefix + "internal/engine",
				modulePrefix + "internal/cli",
				modulePrefix + "internal/gui",
				modulePrefix + "internal/inspect",
				modulePrefix + "internal/setup",
				modulePrefix + "internal/cfgflow",
				modulePrefix + "internal/netprobe",
				modulePrefix + "internal/launch",
				modulePrefix + "internal/agents/codex",
				modulePrefix + "internal/agents/claude",
				modulePrefix + "internal/agents/antigravity",
			},
		},
		// R8: UI layers (cli/gui) must go through internal/engine rather than directly importing sibling flow packages.
		boundaryRule{
			id:       "R8-ui-via-engine-facade",
			packages: []string{"internal/cli", "internal/gui"},
			forbidden: []string{
				modulePrefix + "internal/inspect",
				modulePrefix + "internal/setup",
				modulePrefix + "internal/cfgflow",
				modulePrefix + "internal/netprobe",
				modulePrefix + "internal/launch",
			},
		},
	)
	return rules
}

func transitiveArchitectureRules() []transitiveRule {
	return []transitiveRule{
		// R6-base: Pure foundation packages must never transitively depend on exec, HTTP, or Windows APIs.
		{
			id: "R6-base-transitive-pure",
			packages: []string{
				"internal/catalog",
				"internal/redact",
				"internal/i18n",
			},
			forbidden: []string{
				"os/exec",
				"net/http",
				"golang.org/x/sys/windows",
				"golang.org/x/sys/windows/registry",
			},
		},
		// R6-core: All 7 R6 cross-platform core packages must never transitively depend on os/exec.
		{
			id: "R6-core-transitive-no-exec",
			packages: []string{
				"internal/catalog",
				"internal/config",
				"internal/profile",
				"internal/provider",
				"internal/verify",
				"internal/redact",
				"internal/i18n",
			},
			forbidden: []string{
				"os/exec",
			},
		},
		// R6-offline: Offline R6 packages must never transitively depend on net/http.
		{
			id: "R6-offline-transitive-no-http",
			packages: []string{
				"internal/config",
				"internal/profile",
			},
			forbidden: []string{
				"net/http",
			},
		},
	}
}

func checkSourceImports(relPkg, filename string, src any, rules []boundaryRule) ([]string, []string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, src, parser.ImportsOnly)
	if err != nil {
		return nil, nil, err
	}
	var violations []string
	imports := make([]string, 0, len(file.Imports))
	for _, imp := range file.Imports {
		impPath, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		imports = append(imports, impPath)
		pos := fset.Position(imp.Pos())
		baseName := filepath.Base(filename)
		for _, rule := range rules {
			if !slices.Contains(rule.packages, relPkg) {
				continue
			}
			if slices.Contains(rule.excludeFiles, baseName) {
				continue
			}
			if slices.Contains(rule.forbidden, impPath) {
				violations = append(violations, fmt.Sprintf("[%s] %s:%d imports forbidden %q", rule.id, filename, pos.Line, impPath))
			}
		}
	}
	return violations, imports, nil
}

func checkTransitiveImports(graph map[string][]string, rules []transitiveRule) []string {
	var violations []string
	for _, rule := range rules {
		for _, rootPkg := range rule.packages {
			visited := map[string]bool{rootPkg: true}
			parent := map[string]string{}
			queue := []string{rootPkg}
			reported := map[string]bool{}
			for len(queue) > 0 {
				cur := queue[0]
				queue = queue[1:]
				for _, imp := range graph[cur] {
					if slices.Contains(rule.forbidden, imp) && !reported[imp] {
						reported[imp] = true
						chain := []string{imp}
						for n := cur; n != ""; n = parent[n] {
							chain = append(chain, n)
						}
						slices.Reverse(chain)
						violations = append(violations, fmt.Sprintf("[%s] %s transitively imports forbidden %q (%s)", rule.id, rootPkg, imp, strings.Join(chain, " -> ")))
						continue
					}
					if strings.HasPrefix(imp, modulePrefix) {
						nextPkg := strings.TrimPrefix(imp, modulePrefix)
						if !visited[nextPkg] {
							visited[nextPkg] = true
							parent[nextPkg] = cur
							queue = append(queue, nextPkg)
						}
					}
				}
			}
		}
	}
	return violations
}

func TestArchitectureImportBoundaries(t *testing.T) {
	rules := architectureRules()
	tRules := transitiveArchitectureRules()
	root := "."
	scannedFiles := 0
	var violations []string
	importGraph := map[string][]string{}
	seenEdge := map[string]map[string]bool{}

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		scannedFiles++
		relDir := filepath.ToSlash(filepath.Dir(path))
		relPkg := "internal"
		if relDir != "." {
			relPkg = "internal/" + relDir
		}
		v, imps, pErr := checkSourceImports(relPkg, path, nil, rules)
		if pErr != nil {
			return fmt.Errorf("parse %s: %w", path, pErr)
		}
		violations = append(violations, v...)
		if seenEdge[relPkg] == nil {
			seenEdge[relPkg] = map[string]bool{}
		}
		for _, imp := range imps {
			if !seenEdge[relPkg][imp] {
				seenEdge[relPkg][imp] = true
				importGraph[relPkg] = append(importGraph[relPkg], imp)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir failed: %v", err)
	}
	if scannedFiles < 50 {
		t.Fatalf("fail-closed: expected >= 50 non-test Go files under internal/, scanned only %d", scannedFiles)
	}
	violations = append(violations, checkTransitiveImports(importGraph, tRules)...)
	if len(violations) > 0 {
		t.Fatalf("architecture import boundary violations (%d):\n  %s", len(violations), strings.Join(violations, "\n  "))
	}
	t.Logf("AST architecture boundary gate passed across %d non-test Go files (all OS build tags scanned, including transitive R6 closure)", scannedFiles)
}

func TestArchitectureBoundaryDetectorCatchesViolations(t *testing.T) {
	rules := architectureRules()
	cases := []struct {
		pkg  string
		src  string
		want string
	}{
		{
			pkg:  "internal/cfgflow",
			src:  "package cfgflow\nimport _ \"github.com/dingjiai/agent-onboard/internal/netutil\"\n",
			want: "R3-cfgflow-offline-only",
		},
		{
			pkg:  "internal/setup",
			src:  "package setup\nimport _ \"github.com/dingjiai/agent-onboard/internal/config\"\n",
			want: "R2-setup-no-config-or-probe",
		},
		{
			pkg:  "internal/launch",
			src:  "package launch\nimport _ \"github.com/dingjiai/agent-onboard/internal/inspect\"\n",
			want: "R1-sibling-isolation",
		},
		{
			pkg:  "internal/i18n",
			src:  "package i18n\nimport _ \"golang.org/x/sys/windows\"\n",
			want: "R6-core-cross-platform",
		},
		{
			pkg:  "internal/agent",
			src:  "package agent\nimport _ \"github.com/dingjiai/agent-onboard/internal/engine\"\n",
			want: "R7-agent-no-upward-imports",
		},
		{
			pkg:  "internal/gui",
			src:  "package gui\nimport _ \"github.com/dingjiai/agent-onboard/internal/inspect\"\n",
			want: "R8-ui-via-engine-facade",
		},
		{
			pkg:  "internal/cli",
			src:  "package cli\nimport _ \"github.com/dingjiai/agent-onboard/internal/setup\"\n",
			want: "R8-ui-via-engine-facade",
		},
	}
	for _, tc := range cases {
		v, _, err := checkSourceImports(tc.pkg, tc.pkg+"/synthetic.go", tc.src, rules)
		if err != nil {
			t.Fatalf("checkSourceImports(%s): %v", tc.pkg, err)
		}
		if len(v) == 0 || !strings.Contains(v[0], tc.want) {
			t.Fatalf("expected violation containing %q for %s, got %v", tc.want, tc.pkg, v)
		}
	}

	// Verify transitive closure detector catches indirect violations.
	tRules := transitiveArchitectureRules()
	synGraph := map[string][]string{
		"internal/catalog":  {modulePrefix + "internal/helper_a"},
		"internal/helper_a": {"net/http"},
		"internal/provider": {modulePrefix + "internal/helper_b"},
		"internal/helper_b": {"os/exec"},
		"internal/config":   {modulePrefix + "internal/helper_a"},
	}
	tv := checkTransitiveImports(synGraph, tRules)
	for _, want := range []string{"R6-base-transitive-pure", "R6-core-transitive-no-exec", "R6-offline-transitive-no-http"} {
		found := false
		for _, msg := range tv {
			if strings.Contains(msg, want) {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected transitive violation containing %q, got %v", want, tv)
		}
	}
}

func countStructFields(filename string, src any, typeName string) (total, exported int, found bool, err error) {
	file, err := parser.ParseFile(token.NewFileSet(), filename, src, 0)
	if err != nil {
		return 0, 0, false, err
	}
	ast.Inspect(file, func(n ast.Node) bool {
		ts, ok := n.(*ast.TypeSpec)
		if !ok || ts.Name.Name != typeName {
			return !found
		}
		st, ok := ts.Type.(*ast.StructType)
		if !ok {
			return false
		}
		found = true
		for _, f := range st.Fields.List {
			if len(f.Names) == 0 {
				total++
				continue
			}
			for _, name := range f.Names {
				total++
				if ast.IsExported(name.Name) {
					exported++
				}
			}
		}
		return false
	})
	return total, exported, found, nil
}

func TestEngineAntiBloatRatchets(t *testing.T) {
	const (
		maxEngineStructFields   = 42
		maxEngineExportedFields = 38
		maxEngineTestFiles      = 18
	)
	total, exported, found, err := countStructFields("engine/engine.go", nil, "Engine")
	if err != nil || !found || total == 0 {
		t.Fatalf("fail-closed: parse engine.Engine failed (found=%v total=%d err=%v)", found, total, err)
	}
	if total > maxEngineStructFields || exported > maxEngineExportedFields {
		t.Fatalf("engine.Engine field ratchet exceeded (total=%d/%d, exported=%d/%d): do not add fields to engine.Engine; push new dependencies or test seams down into the target subpackage", total, maxEngineStructFields, exported, maxEngineExportedFields)
	}
	synSrc := "package s\ntype Engine struct {\n\tA, B int\n" + strings.Repeat("\tF int\n", maxEngineStructFields-1) + "}\n"
	if st, se, ok, sErr := countStructFields("synthetic.go", synSrc, "Engine"); sErr != nil || !ok || st != maxEngineStructFields+1 || se != maxEngineStructFields+1 {
		t.Fatalf("synthetic field-ratchet self-check failed: total=%d exported=%d found=%v err=%v", st, se, ok, sErr)
	}
	entries, err := os.ReadDir("engine")
	if err != nil {
		t.Fatalf("fail-closed: ReadDir(engine): %v", err)
	}
	testFiles := 0
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), "_test.go") {
			testFiles++
		}
	}
	if testFiles == 0 {
		t.Fatalf("fail-closed: expected >= 1 *_test.go file in internal/engine/")
	}
	if testFiles > maxEngineTestFiles {
		t.Fatalf("internal/engine test-file ratchet exceeded (%d/%d): do not create new *_test.go files in internal/engine/; co-locate new unit tests in the modified target subpackage", testFiles, maxEngineTestFiles)
	}
	t.Logf("Engine anti-bloat ratchets passed: fields=%d/%d exported=%d/%d engine_test_files=%d/%d", total, maxEngineStructFields, exported, maxEngineExportedFields, testFiles, maxEngineTestFiles)
}
