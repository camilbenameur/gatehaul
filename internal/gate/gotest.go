package gate

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// maxLine is the longest line ParseGoTestJSON accepts. Result events are short;
// a longer line is output that was not worth keeping.
const maxLine = 4 << 20

// ErrNoEvents means the output holds no test2json event at all: the command
// was not run with "go test -json", or it died before printing anything.
var ErrNoEvents = errors.New("no go test -json event in the output")

// goEvent is the part of a test2json event that the count needs.
type goEvent struct {
	Action  string `json:"Action"`
	Package string `json:"Package"`
	Test    string `json:"Test"`
}

// ParseGoTestJSON counts the tests of "go test -json" output. Only the final
// event of each test counts (pass, fail or skip), and a test that reports
// twice, as with -count=2, counts once: the last report wins. Subtests are
// tests of their own, so a parent and its subtests all count. Lines that are
// not JSON events (build output, shell noise) and events of other kinds
// (run, output, package results) are ignored. Output without a single event is
// ErrNoEvents, which is not the same as a run that executed zero tests.
func ParseGoTestJSON(r io.Reader) (Counts, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), maxLine)
	final := map[[2]string]string{}
	events := 0
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var ev goEvent
		if json.Unmarshal(line, &ev) != nil || ev.Action == "" {
			continue
		}
		events++
		if ev.Test == "" {
			continue
		}
		switch ev.Action {
		case "pass", "fail", "skip":
			final[[2]string{ev.Package, ev.Test}] = ev.Action
		}
	}
	if err := sc.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return Counts{}, fmt.Errorf("a line of the go test output is longer than %d bytes", maxLine)
		}
		return Counts{}, err
	}
	if events == 0 {
		return Counts{}, ErrNoEvents
	}
	var c Counts
	for _, action := range final {
		switch action {
		case "pass":
			c.Passed++
		case "fail":
			c.Failed++
		case "skip":
			c.Skipped++
		}
	}
	return c, nil
}
