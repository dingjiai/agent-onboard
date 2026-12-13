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

var siblingPackages = []string{
	"internal/inspect",
	"internal/setup",
	"internal/cfgflow",
	"internal/netprobe",
	"internal/launch",
}

func architectureRules() []boundaryRule {
	rules := make([]boundaryRule, 0, len(siblingPackages)+5)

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
	)
	return rules
}

func checkSourceImports(relPkg, filename string, src any, rules []boundaryRule) ([]string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, src, parser.ImportsOnly)
	if err != nil {
		return nil, err
	}
	var violations []string
	for _, imp := range file.Imports {
		impPath, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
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
	return violations, nil
}

func TestArchitectureImportBoundaries(t *testing.T) {
	rules := architectureRules()
	root := "."
	scannedFiles := 0
	var violations []string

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
		v, pErr := checkSourceImports(relPkg, path, nil, rules)
		if pErr != nil {
			return fmt.Errorf("parse %s: %w", path, pErr)
		}
		violations = append(violations, v...)
		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir failed: %v", err)
	}
	if scannedFiles < 50 {
		t.Fatalf("fail-closed: expected >= 50 non-test Go files under internal/, scanned only %d", scannedFiles)
	}
	if len(violations) > 0 {
		t.Fatalf("architecture import boundary violations (%d):\n  %s", len(violations), strings.Join(violations, "\n  "))
	}
	t.Logf("AST architecture boundary gate passed across %d non-test Go files (all OS build tags scanned)", scannedFiles)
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
	}
	for _, tc := range cases {
		v, err := checkSourceImports(tc.pkg, tc.pkg+"/synthetic.go", tc.src, rules)
		if err != nil {
			t.Fatalf("checkSourceImports(%s): %v", tc.pkg, err)
		}
		if len(v) == 0 || !strings.Contains(v[0], tc.want) {
			t.Fatalf("expected violation containing %q for %s, got %v", tc.want, tc.pkg, v)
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
		maxEngineStructFields   = 43
		maxEngineExportedFields = 39
		maxEngineTestFiles      = 20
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
