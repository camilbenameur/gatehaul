package gate

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPolicyIsApprovedOnFirstUseThenGuarded(t *testing.T) {
	s := Policies{Dir: t.TempDir()}
	p := Policy{Parser: ParserGoTestJSON, Command: "go test -json ./...", Dir: "api"}
	now := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)

	if st, _, err := s.Check("o/r", p); err != nil || st != PolicyNew {
		t.Fatalf("first use = %v, %v; want new", st, err)
	}
	if err := s.Approve("o/r", p, now); err != nil {
		t.Fatal(err)
	}
	if st, a, err := s.Check("o/r", p); err != nil || st != PolicySame || a.ApprovedAt != "2026-11-18T09:00:00Z" {
		t.Fatalf("same policy = %v, %+v, %v", st, a, err)
	}

	weaker := p
	weaker.Command = "go test -json -run XXX ./..."
	st, a, err := s.Check("o/r", weaker)
	if err != nil || st != PolicyChanged || a.Command != p.Command {
		t.Fatalf("changed policy = %v, %+v, %v; want changed, naming the approved command", st, a, err)
	}

	// The approval is per repository and per directory.
	if st, _, _ := s.Check("o/other", p); st != PolicyNew {
		t.Fatalf("another repository = %v, want new", st)
	}
	elsewhere := p
	elsewhere.Dir = "web"
	if st, _, _ := s.Check("o/r", elsewhere); st != PolicyNew {
		t.Fatalf("another directory = %v, want new", st)
	}
}

func TestPolicyFingerprintCoversEveryField(t *testing.T) {
	base := Policy{Parser: ParserJUnit, Command: "pytest", Dir: "x"}
	seen := map[string]bool{base.Fingerprint(): true}
	for _, p := range []Policy{
		{Parser: ParserAuto, Command: "pytest", Dir: "x"},
		{Parser: ParserJUnit, Command: "pytest -k a", Dir: "x"},
		{Parser: ParserJUnit, Command: "pytest", Dir: "y"},
	} {
		if seen[p.Fingerprint()] {
			t.Fatalf("%+v has the fingerprint of another policy", p)
		}
		seen[p.Fingerprint()] = true
	}
}

func TestPolicyUnreadableFileIsAnErrorNotAFirstUse(t *testing.T) {
	s := Policies{Dir: t.TempDir()}
	p := Policy{Parser: ParserJUnit, Command: "pytest"}
	if err := s.Approve("o/r", p, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path("o/r", ""), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Check("o/r", p); err == nil {
		t.Fatal("a damaged approval must not read as a first use")
	}
	if matches, _ := filepath.Glob(filepath.Join(s.Dir, "gates", "*.tmp")); len(matches) != 0 {
		t.Fatalf("temporary files left: %v", matches)
	}
}
