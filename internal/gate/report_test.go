package gate

import (
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

const nonce = "0a1b2c3d4e5f6071"

func TestCountChoosesTheParser(t *testing.T) {
	goLines := fixture(t, "go-pass.jsonl")
	junit := Prefix(nonce) + `<testsuite>` + "\n" + Prefix(nonce) + `<testcase name="a"/>` + "\n" + Prefix(nonce) + `</testsuite>` + "\n"
	tests := []struct {
		name       string
		parser     string
		data       string
		wantParser string
		want       Counts
		wantErr    string
	}{
		{"go", ParserGoTestJSON, goLines, ParserGoTestJSON, Counts{Passed: 3, Skipped: 1}, ""},
		{"junit", ParserJUnit, junit, ParserJUnit, Counts{Passed: 1}, ""},
		{"auto picks go", ParserAuto, goLines, ParserGoTestJSON, Counts{Passed: 3, Skipped: 1}, ""},
		{"auto picks the report when there is one", ParserAuto, goLines + junit, ParserJUnit, Counts{Passed: 1}, ""},
		{"junit without a report", ParserJUnit, goLines, ParserJUnit, Counts{}, "no JUnit report"},
		{"go without events", ParserGoTestJSON, "ok  p  0.1s\n", ParserGoTestJSON, Counts{}, "was the command run with -json"},
		{"auto cannot count plain output", ParserAuto, "ok  p  0.1s\n", ParserGoTestJSON, Counts{}, "neither go test -json events nor a JUnit report"},
		{"another nonce is not a report", ParserJUnit, strings.ReplaceAll(junit, nonce, "ffffffffffffffff"), ParserJUnit, Counts{}, "no JUnit report"},
		{"unknown parser", "regex", goLines, "regex", Counts{}, "unknown parser"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, got, err := Count(tc.parser, []byte(tc.data), nonce)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("error = %v, want one containing %q", err, tc.wantErr)
			}
			if p != tc.wantParser || got != tc.want {
				t.Errorf("parser %q counts %+v, want %q %+v", p, got, tc.wantParser, tc.want)
			}
		})
	}
}

// TestWrapRoundTrip runs the wrapper in bash, keeps the lines Pattern keeps
// (what the host's grep does) and counts them: the whole path of a JUnit report
// from the command to the verdict, without a host.
func TestWrapRoundTrip(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the wrapper is a bash script for the host")
	}
	for _, tool := range []string{"bash", "sed", "grep"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not on PATH", tool)
		}
	}
	run := func(cmd string) (kept string, code int) {
		t.Helper()
		c := exec.Command("bash", "-o", "pipefail", "-c", Wrap(cmd, nonce))
		out, err := c.CombinedOutput()
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		g := exec.Command("grep", "-a", "-E", Pattern(nonce))
		g.Stdin = strings.NewReader(string(out))
		kept1, _ := g.Output()
		return string(kept1), code
	}

	t.Run("a report written to GATEHAUL_JUNIT is counted", func(t *testing.T) {
		kept, code := run(`printf 'no newline at the end of this output'; cp ` + shellPath(t, "testdata/junit-mixed.xml") + ` "$GATEHAUL_JUNIT"; exit 3`)
		if code != 3 {
			t.Fatalf("exit code = %d, want the command's 3", code)
		}
		_, got, err := Count(ParserJUnit, []byte(kept), nonce)
		if err != nil || got != (Counts{Passed: 2, Failed: 2, Skipped: 1}) {
			t.Fatalf("counts = %+v, %v", got, err)
		}
	})
	t.Run("go test events pass through untouched", func(t *testing.T) {
		kept, code := run(`cat ` + shellPath(t, "testdata/go-pass.jsonl"))
		if code != 0 {
			t.Fatalf("exit code = %d", code)
		}
		_, got, err := Count(ParserAuto, []byte(kept), nonce)
		if err != nil || got != (Counts{Passed: 3, Skipped: 1}) {
			t.Fatalf("counts = %+v, %v", got, err)
		}
	})
	t.Run("a command that exits early does not escape the wrapper", func(t *testing.T) {
		kept, code := run(`echo hi; exit 7`)
		if code != 7 || strings.Contains(kept, "@@") {
			t.Fatalf("exit %d, kept %q", code, kept)
		}
	})
	t.Run("a forged line without the nonce is not a report", func(t *testing.T) {
		kept, _ := run(`echo '@@gatehaul-ffffffffffffffff@@ <testsuite><testcase name="x"/></testsuite>'`)
		if _, _, err := Count(ParserJUnit, []byte(kept), nonce); err == nil {
			t.Fatal("a line with another nonce was taken for the report")
		}
	})
}

func TestDefaultCommand(t *testing.T) {
	if DefaultCommand(ParserGoTestJSON) != "go test -json ./..." || !strings.Contains(DefaultCommand(ParserJUnit), "$GATEHAUL_JUNIT") {
		t.Fatal("default commands changed")
	}
	if DefaultCommand("regex") != "" || ValidParser("regex") || !ValidParser(ParserAuto) {
		t.Fatal("only go-test-json, junit and auto can certify")
	}
}
