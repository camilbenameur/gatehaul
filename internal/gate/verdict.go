package gate

import (
	"fmt"

	"github.com/camilbenameur/gatehaul/internal/out"
)

// Input is everything the verdict depends on, all of it known on the laptop.
// It is only computed for a job whose command succeeded: a failing command has
// its own exit code and never reaches the rules.
type Input struct {
	Counts     Counts
	CountErr   string // not empty when the tests could not be counted
	TreeDirty  bool   // the command changed tracked files (the job's manifest)
	Ratchet    int    // the lowest count that is still accepted, 0 when none
	AcceptDrop bool   // a human approved a count below the ratchet
}

// Verdict is the decision. Exit is 0 for a green gate and out.ExitFalseGreen
// otherwise. Ratchet is the value to store when the gate is green: never lower
// than the old one, unless the drop was accepted.
type Verdict struct {
	Green   bool
	Exit    int
	Code    out.Code
	Reason  string
	Fix     string
	Ratchet int
}

// Evaluate applies the rules of docs/SPEC.md §3, in this order: tests that
// cannot be counted, zero tests executed, failed tests in the report of a
// command that exited 0, a count below the ratchet, then a tree that is no
// longer clean. The first rule that applies decides.
func Evaluate(in Input) Verdict {
	n := in.Counts.Executed()
	switch {
	case in.CountErr != "":
		return falseGreen(out.CodeUnverifiable, "the tests could not be counted: "+in.CountErr,
			"make the command write go test -json output, or a JUnit report to $GATEHAUL_JUNIT (pytest --junitxml=\"$GATEHAUL_JUNIT\")")
	case n == 0:
		return falseGreen(out.CodeZeroTests,
			fmt.Sprintf("the command succeeded but executed no test (%d skipped)", in.Counts.Skipped),
			"check the test filter and the packages the command covers; a gate that runs nothing never turns green")
	case in.Counts.Failed > 0:
		return falseGreen(out.CodeFailedTests,
			fmt.Sprintf("the command exited 0 but its report holds %d failed test(s)", in.Counts.Failed),
			"make the command fail when a test fails (no \"|| true\", no ignored exit status)")
	case n < in.Ratchet && !in.AcceptDrop:
		return falseGreen(out.CodeBelowRatchet,
			fmt.Sprintf("%d tests executed, fewer than the ratchet of %d", n, in.Ratchet),
			"restore the missing tests; a person who accepts the drop runs the gate again with --accept-drop")
	case in.TreeDirty:
		return falseGreen(out.CodeTreeDirtyAfter, "the command changed tracked files, so the tested tree is not the committed one",
			"commit what the command generates, or run it with gatehaul gen instead")
	}
	// Here n >= in.Ratchet, or the drop was accepted: the new ratchet is n, so
	// it only goes down through --accept-drop.
	return Verdict{Green: true, Exit: out.ExitOK, Ratchet: n}
}

func falseGreen(code out.Code, reason, fix string) Verdict {
	return Verdict{Exit: out.ExitFalseGreen, Code: code, Reason: reason, Fix: fix}
}
