package gate

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"strings"
)

// Parsers.
const (
	ParserGoTestJSON = "go-test-json"
	ParserJUnit      = "junit"
	ParserAuto       = "auto" // JUnit when the command wrote a report, else go test -json
)

// ValidParser reports whether name is a parser that can certify.
func ValidParser(name string) bool {
	switch name {
	case ParserGoTestJSON, ParserJUnit, ParserAuto:
		return true
	}
	return false
}

// DefaultCommand is the command of a detected gate for parser, or "" when
// gatehaul cannot count that kind of report yet.
func DefaultCommand(parser string) string {
	switch parser {
	case ParserGoTestJSON:
		return "go test -json ./..."
	case ParserJUnit:
		return `pytest --junitxml="$GATEHAUL_JUNIT"`
	}
	return ""
}

// ParserOf is the parser that counts cmd: ParserAuto becomes that of the
// default command when cmd is one, so that the detected gate and the same
// command typed by hand are one gate.
func ParserOf(parser, cmd string) string {
	if parser == ParserAuto {
		for _, p := range []string{ParserGoTestJSON, ParserJUnit} {
			if cmd == DefaultCommand(p) {
				return p
			}
		}
	}
	return parser
}

// Prefix starts every line of the JUnit report that Wrap prints. The nonce is
// drawn by the controller for each job, so that a line of ordinary output does
// not look like a report.
func Prefix(nonce string) string { return "@@gatehaul-" + nonce + "@@ " }

// Pattern is the extended regular expression that keeps, in the job's log,
// only the lines the count needs: the result events of go test -json and the
// lines of the JUnit report. The host searches the log with it and returns only
// the matching lines, so that a log of megabytes costs little to fetch.
func Pattern(nonce string) string {
	return `"Action":"(pass|fail|skip)"|^` + Prefix(nonce)
}

// Wrap makes a command ready to be gated. cmd runs in a subshell, with
// GATEHAUL_JUNIT naming an empty file outside the work tree where a JUnit
// report can be written; when it holds one, it is printed after the command,
// one element per line, each line starting with Prefix(nonce). The status of
// cmd is the status of the job. The nonce is hexadecimal.
//
// The results that go test cached are expired first: it would print their
// events again without running the tests, and Count cannot tell them apart. The
// environment of cmd is left alone (GOFLAGS=-count=1 would override the flags
// of a Makefile), and so is the build cache.
func Wrap(cmd, nonce string) string {
	return "GATEHAUL_JUNIT=$(mktemp) || exit 1\n" +
		"export GATEHAUL_JUNIT\n" +
		"GOTOOLCHAIN=local go clean -testcache >/dev/null 2>&1 || true\n" +
		"(\n" + cmd + "\n)\n" +
		"gatehaul_rc=$?\n" +
		"if [ -s \"$GATEHAUL_JUNIT\" ]; then\n" +
		"  echo\n" +
		"  sed 's/>/>\\n/g' \"$GATEHAUL_JUNIT\" | sed 's/^/" + Prefix(nonce) + "/'\n" +
		"fi\n" +
		"rm -f \"$GATEHAUL_JUNIT\"\n" +
		"exit \"$gatehaul_rc\"\n"
}

// Count reads the lines that Pattern kept, and counts the tests with parser.
// It returns the name of the parser that counted (for ParserAuto, the one it
// chose). The error says why the tests could not be counted.
func Count(parser string, filtered []byte, nonce string) (string, Counts, error) {
	junit := extractJUnit(filtered, Prefix(nonce))
	switch parser {
	case ParserJUnit:
		return countJUnit(junit)
	case ParserGoTestJSON:
		return countGo(filtered)
	case ParserAuto:
		if len(junit) > 0 {
			return countJUnit(junit)
		}
		c, err := ParseGoTestJSON(bytes.NewReader(filtered))
		if errors.Is(err, ErrNoEvents) {
			err = errors.New("the output holds neither go test -json events nor a JUnit report")
		}
		return ParserGoTestJSON, c, err
	}
	return parser, Counts{}, fmt.Errorf("unknown parser %q", parser)
}

func countGo(filtered []byte) (string, Counts, error) {
	c, err := ParseGoTestJSON(bytes.NewReader(filtered))
	if errors.Is(err, ErrNoEvents) {
		err = errors.New("no go test -json event in the output (was the command run with -json?)")
	}
	return ParserGoTestJSON, c, err
}

func countJUnit(junit []byte) (string, Counts, error) {
	if len(junit) == 0 {
		return ParserJUnit, Counts{}, errors.New(`the command wrote no JUnit report to $GATEHAUL_JUNIT (pytest --junitxml="$GATEHAUL_JUNIT")`)
	}
	c, err := ParseJUnit(bytes.NewReader(junit))
	return ParserJUnit, c, err
}

// extractJUnit joins the report lines that start with prefix, without it.
func extractJUnit(data []byte, prefix string) []byte {
	var b bytes.Buffer
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64<<10), maxLine)
	for sc.Scan() {
		if rest, ok := strings.CutPrefix(sc.Text(), prefix); ok {
			b.WriteString(rest)
			b.WriteByte('\n')
		}
	}
	return b.Bytes()
}
