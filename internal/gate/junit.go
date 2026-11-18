package gate

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
)

// ErrNoSuite means the document is XML but holds no testsuite element.
var ErrNoSuite = errors.New("no testsuite element: this is not a JUnit report")

// ParseJUnit counts the test cases of a JUnit XML report (pytest --junitxml,
// and any tool that writes the same format). It counts the testcase elements
// themselves, never the tests="" attributes, which a tool can get wrong: a
// case with a failure or error child failed, one with a skipped child was
// skipped, the others passed. A failure or error that sits outside any test
// case (a suite that could not be collected) counts as one failed test.
// Truncated or malformed XML is an error.
func ParseJUnit(r io.Reader) (Counts, error) {
	dec := xml.NewDecoder(r)
	dec.CharsetReader = func(label string, in io.Reader) (io.Reader, error) {
		switch strings.ToLower(label) {
		case "utf-8", "utf8", "us-ascii", "ascii":
			return in, nil
		}
		return nil, fmt.Errorf("unsupported XML encoding %q (UTF-8 only)", label)
	}
	var (
		c      Counts
		suites int
		inCase bool
		failed bool
		skip   bool
	)
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return Counts{}, fmt.Errorf("junit xml: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "testsuite":
				suites++
			case "testcase":
				inCase, failed, skip = true, false, false
			case "failure", "error":
				if inCase {
					failed = true
				} else {
					c.Failed++
				}
			case "skipped":
				if inCase {
					skip = true
				}
			}
		case xml.EndElement:
			if t.Name.Local != "testcase" || !inCase {
				continue
			}
			inCase = false
			switch {
			case failed:
				c.Failed++
			case skip:
				c.Skipped++
			default:
				c.Passed++
			}
		}
	}
	if suites == 0 {
		return Counts{}, ErrNoSuite
	}
	return c, nil
}
