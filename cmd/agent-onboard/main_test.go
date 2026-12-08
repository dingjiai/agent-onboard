package main

import "testing"

func TestIsJSONOutputModeDiagLogAndBundleHint(t *testing.T) {
	cases := []struct {
		args        []string
		wantJSON    bool
		wantDiagLog bool
		wantHint    bool
	}{
		{nil, false, true, true},
		{[]string{"install"}, false, true, true},
		{[]string{"configure"}, false, true, true},
		{[]string{"update"}, false, true, true},
		{[]string{"doctor"}, false, true, true},
		{[]string{"doctor", "--bundle"}, false, true, false},
		{[]string{"doctor", "-bundle"}, false, true, false},
		{[]string{"doctor", "--bundle=true"}, false, true, false},
		{[]string{"doctor", "--bundle=false"}, false, true, true},
		{[]string{"doctor", "--bundle-out", "diag.zip"}, false, true, false},
		{[]string{"doctor", "--bundle-out=diag.zip"}, false, true, false},
		{[]string{"doctor", "--json"}, true, false, false},
		{[]string{"doctor", "--json", "--bundle"}, true, false, false},
		{[]string{"doctor", "--bundle", "--json"}, true, false, false},
		{[]string{"doctor", "--json", "--bundle-out", "diag.zip"}, true, false, false},
		{[]string{"doctor", "--bundle-out", "--json"}, false, true, false},
		{[]string{"doctor", "-json"}, true, false, false},
		{[]string{"doctor", "--json=true"}, true, false, false},
		{[]string{"doctor", "--json=false"}, false, true, true},
		{[]string{"doctor", "--json", "--help"}, false, false, false},
		{[]string{"doctor", "--bundle", "--help"}, false, false, false},
		{[]string{"doctor", "-h"}, false, false, false},
		{[]string{"install", "--help"}, false, false, false},
		{[]string{"--help"}, false, false, false},
		{[]string{"help"}, false, false, false},
		{[]string{"uninstall", "--yes"}, false, false, true},
		{[]string{"--version"}, false, false, false},
		{[]string{"version"}, false, false, false},
	}

	for _, tc := range cases {
		if got := isJSONOutputMode(tc.args); got != tc.wantJSON {
			t.Fatalf("isJSONOutputMode(%v) = %v, want %v", tc.args, got, tc.wantJSON)
		}
		if got := shouldEnableDiagLog(tc.args); got != tc.wantDiagLog {
			t.Fatalf("shouldEnableDiagLog(%v) = %v, want %v", tc.args, got, tc.wantDiagLog)
		}
		if got := shouldShowBundleHint(tc.args); got != tc.wantHint {
			t.Fatalf("shouldShowBundleHint(%v) = %v, want %v", tc.args, got, tc.wantHint)
		}
	}
}
