package gate

import (
	"testing"

	"github.com/camilbenameur/gatehaul/internal/out"
)

func TestEvaluate(t *testing.T) {
	tests := []struct {
		name        string
		in          Input
		wantExit    int
		wantCode    out.Code
		wantRatchet int
	}{
		{"green on a first run", Input{Counts: Counts{Passed: 12}}, out.ExitOK, "", 12},
		{"green raises the ratchet", Input{Counts: Counts{Passed: 15}, Ratchet: 12}, out.ExitOK, "", 15},
		{"green at the ratchet keeps it", Input{Counts: Counts{Passed: 12}, Ratchet: 12}, out.ExitOK, "", 12},
		{"skipped tests do not count", Input{Counts: Counts{Passed: 10, Skipped: 5}, Ratchet: 12}, out.ExitFalseGreen, out.CodeBelowRatchet, 0},
		{"zero tests", Input{Counts: Counts{}}, out.ExitFalseGreen, out.CodeZeroTests, 0},
		{"only skipped tests", Input{Counts: Counts{Skipped: 4}}, out.ExitFalseGreen, out.CodeZeroTests, 0},
		{"zero tests even when a drop is accepted", Input{Counts: Counts{}, Ratchet: 5, AcceptDrop: true}, out.ExitFalseGreen, out.CodeZeroTests, 0},
		{"below the ratchet", Input{Counts: Counts{Passed: 11}, Ratchet: 12}, out.ExitFalseGreen, out.CodeBelowRatchet, 0},
		{"a drop accepted lowers the ratchet", Input{Counts: Counts{Passed: 11}, Ratchet: 12, AcceptDrop: true}, out.ExitOK, "", 11},
		{"accepting a drop that is not one changes nothing", Input{Counts: Counts{Passed: 14}, Ratchet: 12, AcceptDrop: true}, out.ExitOK, "", 14},
		{"dirty tree", Input{Counts: Counts{Passed: 12}, TreeDirty: true}, out.ExitFalseGreen, out.CodeTreeDirtyAfter, 0},
		{"a dirty tree is not excused by accepting a drop", Input{Counts: Counts{Passed: 3}, Ratchet: 12, AcceptDrop: true, TreeDirty: true}, out.ExitFalseGreen, out.CodeTreeDirtyAfter, 0},
		{"failures in the report of a command that exited 0", Input{Counts: Counts{Passed: 11, Failed: 1}}, out.ExitFalseGreen, out.CodeFailedTests, 0},
		{"not countable", Input{CountErr: "no report"}, out.ExitFalseGreen, out.CodeUnverifiable, 0},
		{"not countable beats everything", Input{CountErr: "no report", Counts: Counts{Passed: 12}, AcceptDrop: true}, out.ExitFalseGreen, out.CodeUnverifiable, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			v := Evaluate(tc.in)
			if v.Exit != tc.wantExit || v.Code != tc.wantCode || v.Green != (tc.wantExit == out.ExitOK) {
				t.Fatalf("verdict = %+v, want exit %d code %q", v, tc.wantExit, tc.wantCode)
			}
			if v.Green && v.Ratchet != tc.wantRatchet {
				t.Errorf("ratchet = %d, want %d", v.Ratchet, tc.wantRatchet)
			}
			if !v.Green && (v.Reason == "" || v.Fix == "") {
				t.Errorf("a false green needs a reason and a fix: %+v", v)
			}
		})
	}
}
