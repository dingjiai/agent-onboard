package main

import "testing"

func TestIsJSONOutputModeAndDiagLogSuppression(t *testing.T) {
	cases := []struct {
		args        []string
		wantJSON    bool
		wantDiagLog bool
	}{
		{nil, false, true},
		{[]string{"doctor"}, false, true},
		{[]string{"doctor", "--json"}, true, false},
		{[]string{"doctor", "-json"}, true, false},
		{[]string{"doctor", "--json=true"}, true, false},
		{[]string{"doctor", "--json=false"}, false, true},
		{[]string{"doctor", "--json", "--help"}, false, false},
		{[]string{"doctor", "-h"}, false, false},
		{[]string{"uninstall", "--yes"}, false, false},
		{[]string{"--version"}, false, false},
	}

	for _, tc := range cases {
		if got := isJSONOutputMode(tc.args); got != tc.wantJSON {
			t.Fatalf("isJSONOutputMode(%v) = %v, want %v", tc.args, got, tc.wantJSON)
		}
		if got := shouldEnableDiagLog(tc.args); got != tc.wantDiagLog {
			t.Fatalf("shouldEnableDiagLog(%v) = %v, want %v", tc.args, got, tc.wantDiagLog)
		}
	}
}
