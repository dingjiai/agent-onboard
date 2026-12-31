package catalog

import (
	"slices"
	"testing"
)

func TestGlobalCatalogAndRecipesIntegrity(t *testing.T) {
	comps := AllComponents()
	if len(comps) != 8 {
		t.Fatalf("AllComponents len = %d, want 8", len(comps))
	}

	// Verify pinned values required by architecture lock.
	pwsh, ok := GetComponent(ComponentPwsh)
	if !ok {
		t.Fatal("missing pwsh component")
	}
	if pwsh.PinnedVersion != "7.7.1" || pwsh.StripTopDir {
		t.Fatalf("unexpected pwsh spec: ver=%q stripTopDir=%v", pwsh.PinnedVersion, pwsh.StripTopDir)
	}
	if pwsh.PinnedSHA256["amd64"] != PinnedPwshSHA256AMD64 || pwsh.PinnedSHA256["arm64"] != PinnedPwshSHA256ARM64 {
		t.Fatalf("unexpected pwsh sha256 map: %+v", pwsh.PinnedSHA256)
	}

	node, ok := GetComponent(ComponentNode)
	if !ok || node.PinnedVersion != "26.15.1" || !node.StripTopDir {
		t.Fatalf("unexpected node spec: %+v", node)
	}

	wt, ok := GetComponent(ComponentWT)
	if !ok || wt.StoreProductID != "9N0DX20HK701" || wt.AppxPackageName != "Microsoft.WindowsTerminal" {
		t.Fatalf("unexpected wt spec: %+v", wt)
	}

	// Every TargetRecipe must reference valid GlobalCatalog components.
	recipes := AllTargetRecipes()
	if len(recipes) != 4 {
		t.Fatalf("AllTargetRecipes len = %d, want 4", len(recipes))
	}
	for _, r := range recipes {
		if _, ok := GetComponent(r.MainComponentID); !ok {
			t.Errorf("recipe %q references unknown main component %q", r.ID, r.MainComponentID)
		}
		for _, dep := range r.RequiredDeps {
			if _, ok := GetComponent(dep.ComponentID); !ok {
				t.Errorf("recipe %q references unknown required dep %q", r.ID, dep.ComponentID)
			}
		}
		for _, rec := range r.RecommendedDeps {
			if _, ok := GetComponent(rec.ComponentID); !ok {
				t.Errorf("recipe %q references unknown recommended dep %q", r.ID, rec.ComponentID)
			}
		}
	}

	// Verify locked MinVersion and git placement.
	codexCLI, _ := GetTargetRecipe("codex")
	if codexCLI.ID != ComponentCodexCLI || len(codexCLI.RequiredDeps) != 1 || codexCLI.RequiredDeps[0].MinVersion != "18.0.0" {
		t.Fatalf("unexpected codex-cli recipe: %+v", codexCLI)
	}
	codexApp, _ := GetTargetRecipe(ComponentCodexApp)
	if len(codexApp.RequiredDeps) != 0 {
		t.Fatalf("codex-app must have no required deps, got %+v", codexApp.RequiredDeps)
	}
	for _, rec := range codexApp.RecommendedDeps {
		if rec.ComponentID == ComponentWT {
			t.Fatal("codex-app must not recommend wt")
		}
	}
	claudeCLI, _ := GetTargetRecipe("claude")
	if claudeCLI.ID != ComponentClaudeCLI || len(claudeCLI.RequiredDeps) != 1 ||
		claudeCLI.RequiredDeps[0].ComponentID != ComponentNode || claudeCLI.RequiredDeps[0].MinVersion != "22.0.0" {
		t.Fatalf("unexpected claude-cli required deps: %+v", claudeCLI.RequiredDeps)
	}
	var claudeRecIDs []string
	for _, rec := range claudeCLI.RecommendedDeps {
		claudeRecIDs = append(claudeRecIDs, rec.ComponentID)
	}
	if !slices.Contains(claudeRecIDs, ComponentGit) || !slices.Contains(claudeRecIDs, ComponentPwsh) || !slices.Contains(claudeRecIDs, ComponentWT) {
		t.Fatalf("claude-cli recommended deps should include git, pwsh, wt; got %v", claudeRecIDs)
	}
	agyCLI, _ := GetTargetRecipe("agy")
	if agyCLI.ID != ComponentAntigravityCLI || len(agyCLI.RequiredDeps) != 0 || agyCLI.AuthScope != AuthScopeAntigravityCLI {
		t.Fatalf("unexpected antigravity-cli recipe: %+v", agyCLI)
	}
}

func TestResolveAlias(t *testing.T) {
	cases := map[string]string{
		"codex":       ComponentCodexCLI,
		" CODEX ":     ComponentCodexCLI,
		"claude":      ComponentClaudeCLI,
		"antigravity": ComponentAntigravityCLI,
		"agy":         ComponentAntigravityCLI,
		"git-bash":    ComponentGit,
		"codex-app":   ComponentCodexApp,
		"pwsh":        ComponentPwsh,
		"wt":          ComponentWT,
		"unknown-id":  "unknown-id",
	}
	for in, want := range cases {
		if got := ResolveAlias(in); got != want {
			t.Errorf("ResolveAlias(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseAndCompareVersion(t *testing.T) {
	// Git for Windows 4-part preservation (prevents 2.56.1 < 2.56.1.2 false-positive updates).
	if got := NormalizeVersion("git version 2.56.1.windows.2"); got != "2.56.1.2" {
		t.Fatalf("NormalizeVersion(git) = %q, want 2.56.1.2", got)
	}
	if IsUpdateAvailable("git version 2.56.1.windows.2", "2.56.1.2") {
		t.Fatal("expected git 2.56.1.windows.2 == 2.56.1.2 (no update)")
	}
	if !IsUpdateAvailable("git version 2.56.1.windows.1", "2.56.1.2") {
		t.Fatal("expected git 2.56.1.windows.1 < 2.56.1.2 (update available)")
	}

	// 4-part MSIX versions.
	if !IsUpdateAvailable("1.22.10352.0", "1.22.10731.0") {
		t.Fatal("expected 1.22.10731.0 > 1.22.10352.0")
	}
	if IsUpdateAvailable("1.22.10731.0", "1.22.10352.0") {
		t.Fatal("expected 1.22.10352.0 not newer than 1.22.10731.0")
	}

	// 3-part SemVer with noise and prerelease guard.
	if !IsUpdateAvailable("codex-cli 0.175.0", "0.176.0") {
		t.Fatal("expected codex 0.176.0 > 0.175.0")
	}
	if IsUpdateAvailable("7.7.1", "7.8.0-preview.1") {
		t.Fatal("stable install must not treat prerelease as update")
	}

	// MinVersion floor checks.
	if !MeetsMinVersion("v22.0.0", "22.0.0") {
		t.Fatal("v22.0.0 should meet 22.0.0")
	}
	if MeetsMinVersion("v20.19.0", "22.0.0") {
		t.Fatal("v20.19.0 must NOT meet 22.0.0")
	}
	if MeetsMinVersion("v22.0.0-rc.1", "22.0.0") {
		t.Fatal("prerelease v22.0.0-rc.1 must NOT meet stable 22.0.0")
	}
	if !MeetsMinVersion("v18.19.1", "18.0.0") {
		t.Fatal("v18.19.1 should meet 18.0.0")
	}
}

func TestComputeTargetEnvStateThreeStateIronLaw(t *testing.T) {
	tests := []struct {
		name      string
		in        TargetEvalInput
		wantState string
		wantOpen  bool
	}{
		{
			name: "missing main program disables launch",
			in: TargetEvalInput{
				Main:         ComponentEval{Installed: false},
				RequiredDeps: []RequiredDepEval{{ComponentEval: ComponentEval{Installed: true, Version: "26.15.0"}, MinVersion: "22.0.0"}},
			},
			wantState: EnvStateMissing,
			wantOpen:  false,
		},
		{
			name: "required dep below MinVersion counts as missing and disables launch",
			in: TargetEvalInput{
				Main:         ComponentEval{Installed: true, Version: "2.1.200"},
				RequiredDeps: []RequiredDepEval{{ComponentEval: ComponentEval{Installed: true, Version: "20.18.0", UpdateAvailable: true}, MinVersion: "22.0.0"}},
			},
			wantState: EnvStateMissing,
			wantOpen:  false,
		},
		{
			name: "required dep meets MinVersion but outdated -> outdated and launch allowed",
			in: TargetEvalInput{
				Main:         ComponentEval{Installed: true, Version: "2.1.200", UpdateAvailable: false},
				RequiredDeps: []RequiredDepEval{{ComponentEval: ComponentEval{Installed: true, Version: "22.14.0", UpdateAvailable: true}, MinVersion: "22.0.0"}},
			},
			wantState: EnvStateOutdated,
			wantOpen:  true,
		},
		{
			name: "main outdated -> outdated and launch allowed",
			in: TargetEvalInput{
				Main:         ComponentEval{Installed: true, Version: "0.175.0", UpdateAvailable: true},
				RequiredDeps: []RequiredDepEval{{ComponentEval: ComponentEval{Installed: true, Version: "26.15.0"}, MinVersion: "18.0.0"}},
			},
			wantState: EnvStateOutdated,
			wantOpen:  true,
		},
		{
			name: "missing or outdated recommended deps NEVER affect latest state or launch",
			in: TargetEvalInput{
				Main:         ComponentEval{Installed: true, Version: "2.1.200", UpdateAvailable: false},
				RequiredDeps: []RequiredDepEval{{ComponentEval: ComponentEval{Installed: true, Version: "26.15.0"}, MinVersion: "22.0.0"}},
				RecommendedDeps: []ComponentEval{
					{Installed: false},
					{Installed: true, Version: "7.4.0", UpdateAvailable: true},
				},
			},
			wantState: EnvStateLatest,
			wantOpen:  true,
		},
		{
			name: "app with no required deps installed and latest",
			in: TargetEvalInput{
				Main:            ComponentEval{Installed: true, Version: "26.1201.5006.0"},
				RequiredDeps:    nil,
				RecommendedDeps: []ComponentEval{{Installed: false}},
			},
			wantState: EnvStateLatest,
			wantOpen:  true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotState, gotOpen := ComputeTargetEnvState(tc.in)
			if gotState != tc.wantState || gotOpen != tc.wantOpen {
				t.Fatalf("ComputeTargetEnvState() = (%q, %v), want (%q, %v)", gotState, gotOpen, tc.wantState, tc.wantOpen)
			}
		})
	}
}

// TestVersionParserIrreducibleSemanticsCounterexamples documents concrete inputs where
// catalog's strict 3-part SemVer and 4-part Windows/Git version parsers intentionally
// diverge from Go x/mod/semver and npm engines.node ranges.
func TestVersionParserIrreducibleSemanticsCounterexamples(t *testing.T) {
	// 1. Strict 3-part ParseSemVer rejects shorthand (accepted by x/mod/semver), leading zeros,
	//    and 4-part Windows/MSIX strings.
	for _, invalid := range []string{"v1", "1.2", "v1.2", "01.2.3", "1.02.3", "1.2.3.4", "2.56.1.windows.2", ">=18.0.0"} {
		if sv, err := ParseSemVer(invalid); err == nil {
			t.Fatalf("ParseSemVer(%q) unexpectedly succeeded: %+v", invalid, sv)
		}
	}

	// 2. ParseSemVer accepts bare 3-part versions without a leading "v" (rejected by x/mod/semver).
	if sv, err := ParseSemVer("22.14.0"); err != nil || sv.String() != "22.14.0" {
		t.Fatalf("ParseSemVer(22.14.0) = (%+v, %v), want 22.14.0", sv, err)
	}

	// 3. ParseVersion handles 4-part Git for Windows & MSIX versions that pure SemVer cannot represent.
	gitV, ok := ParseVersion("git version 2.56.1.windows.2")
	if !ok || !gitV.HasFourth || gitV.Normalized != "2.56.1.2" {
		t.Fatalf("ParseVersion(git) = (%+v, %v), want 4-part 2.56.1.2", gitV, ok)
	}
	msixV, ok := ParseVersion("1.22.10352.0")
	if !ok || !msixV.HasFourth || msixV.Normalized != "1.22.10352.0" {
		t.Fatalf("ParseVersion(msix) = (%+v, %v), want 4-part 1.22.10352.0", msixV, ok)
	}
	// 4th segment matters: 2.56.1.2 > 2.56.1.1 even though first 3 segments are identical.
	gitOld, _ := ParseVersion("2.56.1.1")
	if gitV.Compare(gitOld) <= 0 {
		t.Fatalf("expected 2.56.1.2 > 2.56.1.1, got cmp=%d", gitV.Compare(gitOld))
	}
}

func TestCodexAppPlatformArchAndEffectiveDriver(t *testing.T) {
	spec, ok := GetComponent(ComponentCodexApp)
	if !ok {
		t.Fatal("missing ComponentCodexApp")
	}
	recipe, ok := GetTargetRecipe(ComponentCodexApp)
	if !ok {
		t.Fatal("missing codex-app recipe")
	}
	if !spec.SupportsTarget("windows", "amd64") || !spec.SupportsTarget("windows", "arm64") {
		t.Fatal("codex-app must support windows amd64/arm64")
	}
	if !spec.SupportsTarget("darwin", "arm64") || !recipe.SupportsTarget("darwin", "arm64") {
		t.Fatal("codex-app must support darwin/arm64")
	}
	if spec.SupportsTarget("darwin", "amd64") || recipe.SupportsTarget("darwin", "amd64") {
		t.Fatal("codex-app must exclude Intel Mac (darwin/amd64)")
	}
	if spec.SupportsTarget("linux", "amd64") || recipe.SupportsTarget("linux", "arm64") {
		t.Fatal("codex-app must exclude linux")
	}
	if got := spec.EffectiveDriver("windows"); got != DriverMSStore {
		t.Fatalf("EffectiveDriver(windows) = %q, want %q", got, DriverMSStore)
	}
	if got := spec.EffectiveDriver("darwin"); got != DriverMacApp {
		t.Fatalf("EffectiveDriver(darwin) = %q, want %q", got, DriverMacApp)
	}
}

func TestParseAndCompareDotParts(t *testing.T) {
	p1, ok1 := ParseDotParts("13.2")
	p2, ok2 := ParseDotParts("13.10")
	p3, ok3 := ParseDotParts("13.2.0")
	if !ok1 || !ok2 || !ok3 {
		t.Fatalf("expected valid dot parts, got ok=(%v,%v,%v)", ok1, ok2, ok3)
	}
	if CompareDotParts(p1, p2) != -1 || CompareDotParts(p2, p1) != 1 || CompareDotParts(p1, p3) != 0 {
		t.Fatalf("unexpected CompareDotParts results for %v / %v / %v", p1, p2, p3)
	}
	if p, ok := ParseDotParts("43690"); !ok || len(p) != 1 || p[0] != 43690 {
		t.Fatalf("ParseDotParts(43690) = (%v, %v), want ([43690], true)", p, ok)
	}
	for _, bad := range []string{"", "v1.2.3", "1..2", "1.-2", "1.+2", "1.x"} {
		if p, ok := ParseDotParts(bad); ok {
			t.Fatalf("ParseDotParts(%q) = (%v, true), want false", bad, p)
		}
	}
}
