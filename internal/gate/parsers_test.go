package gate

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The fixtures in testdata are real output: the go-*.jsonl files come from
// "go test -json ./..." in testdata/gopkg (with its test edited for go-fail,
// its test file or its source removed or broken for the other two), and the
// junit-*.xml files from "pytest --junitxml" on a small file of tests.

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestParseGoTestJSON(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    Counts
		wantErr error
	}{
		{"pass with subtests and a skip", fixture(t, "go-pass.jsonl"), Counts{Passed: 3, Skipped: 1}, nil},
		{"a failing subtest fails its parent too", fixture(t, "go-fail.jsonl"), Counts{Passed: 1, Failed: 2, Skipped: 1}, nil},
		{"a package without test files runs no test", fixture(t, "go-notests.jsonl"), Counts{}, nil},
		{"a build failure has no test result", fixture(t, "go-build-failure.jsonl"), Counts{}, nil},
		{"the last report of a test wins (-count=2)", `{"Action":"fail","Package":"p","Test":"TestA"}
{"Action":"pass","Package":"p","Test":"TestA"}
{"Action":"pass","Package":"p","Test":"TestA"}
`, Counts{Passed: 1}, nil},
		{"the same name in two packages counts twice", `{"Action":"pass","Package":"p","Test":"TestA"}
{"Action":"pass","Package":"q","Test":"TestA"}
`, Counts{Passed: 2}, nil},
		{"noise between events is ignored", "building...\n" + `{"Action":"pass","Package":"p","Test":"TestA"}` + "\n{broken\n\nok  p 0.1s\n", Counts{Passed: 1}, nil},
		{"no events at all is not zero tests", "ok  \texample.com/tiny\t0.007s\n", Counts{}, ErrNoEvents},
		{"empty output", "", Counts{}, ErrNoEvents},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseGoTestJSON(strings.NewReader(tc.input))
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v, want %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("counts = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestParseGoTestJSONRefusesAHugeLine(t *testing.T) {
	_, err := ParseGoTestJSON(strings.NewReader(`{"Action":"output","Output":"` + strings.Repeat("x", maxLine) + `"}`))
	if err == nil || !strings.Contains(err.Error(), "longer than") {
		t.Fatalf("error = %v, want a refusal of the long line", err)
	}
}

func TestParseJUnit(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    Counts
		wantErr string
	}{
		{"pytest, passes and a skip", fixture(t, "junit-pass.xml"), Counts{Passed: 2, Skipped: 1}, ""},
		{"pytest, a failure and an error", fixture(t, "junit-mixed.xml"), Counts{Passed: 2, Failed: 2, Skipped: 1}, ""},
		{"pytest, nothing collected", fixture(t, "junit-empty.xml"), Counts{}, ""},
		{"a bare testsuite", `<testsuite><testcase name="a"/><testcase name="b"><failure/></testcase></testsuite>`, Counts{Passed: 1, Failed: 1}, ""},
		{"nested suites", `<testsuites><testsuite><testsuite><testcase name="a"/></testsuite><testcase name="b"/></testsuite></testsuites>`, Counts{Passed: 2}, ""},
		{"the tests attribute is not trusted", `<testsuite tests="50"><testcase name="a"/></testsuite>`, Counts{Passed: 1}, ""},
		{"an error beats a skip in the same case", `<testsuite><testcase name="a"><skipped/><error/></testcase></testsuite>`, Counts{Failed: 1}, ""},
		{"an error outside a case is a failed test", `<testsuite><error message="collection failed"/></testsuite>`, Counts{Failed: 1}, ""},
		{"truncated report", `<testsuite><testcase name="a"/><testcase name=`, Counts{}, "junit xml"},
		{"unclosed element", `<testsuite><testcase name="a"/>`, Counts{}, "junit xml"},
		{"not a junit report", `<html><body/></html>`, Counts{}, ErrNoSuite.Error()},
		{"not xml", `ok  p 0.1s`, Counts{}, ErrNoSuite.Error()},
		{"another encoding", `<?xml version="1.0" encoding="ISO-8859-1"?><testsuite/>`, Counts{}, "unsupported XML encoding"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseJUnit(strings.NewReader(tc.input))
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("error = %v, want one containing %q", err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("counts = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestExecutedLeavesOutSkippedTests(t *testing.T) {
	if got := (Counts{Passed: 3, Failed: 1, Skipped: 9}).Executed(); got != 4 {
		t.Fatalf("Executed = %d, want 4", got)
	}
}
