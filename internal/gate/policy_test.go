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
	if err := s.Approve("o/r", p, now, ""); err != nil {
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

// An approval that an older version stored: the parser of a default command
// typed by hand was "auto", and there was no first_use.
func TestPolicyApprovedAsAutoIsTheDetectedOne(t *testing.T) {
	now := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
	for _, parser := range []string{ParserGoTestJSON, ParserJUnit} {
		s := Policies{Dir: t.TempDir()}
		cmd := DefaultCommand(parser)
		if err := s.Approve("o/r", Policy{Parser: ParserAuto, Command: cmd}, now, ""); err != nil {
			t.Fatal(err)
		}
		if st, _, err := s.Check("o/r", Policy{Parser: ParserOf(ParserAuto, cmd), Command: cmd}); err != nil || st != PolicySame {
			t.Errorf("%s: %v, %v; want the same policy", cmd, st, err)
		}
		if st, _, err := s.Check("o/r", Policy{Parser: ParserAuto, Command: cmd + " -k one"}); err != nil || st != PolicyChanged {
			t.Errorf("another command: %v, %v; want a changed policy", st, err)
		}
	}
	if p := ParserOf(ParserAuto, "make test"); p != ParserAuto {
		t.Errorf("ParserOf(auto, make test) = %q", p)
	}
	if p := ParserOf(ParserJUnit, DefaultCommand(ParserGoTestJSON)); p != ParserJUnit {
		t.Errorf("an explicit parser became %q", p)
	}
}

func TestPolicyIsWithdrawnOnlyByTheJobThatWasFirst(t *testing.T) {
	p := Policy{Parser: ParserAuto, Command: "make test", Dir: "api"}
	now := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
	other := Policy{Parser: ParserAuto, Command: "make check", Dir: "api"}
	for _, c := range []struct {
		name, firstUse, confirmed, nonce string
		want                             bool
	}{
		{"the first job", "aa", "", "aa", true},
		{"another job", "aa", "", "bb", false},
		{"approved by a person", "", "", "aa", false},
		{"approved by a person, a job without a nonce", "", "", "", false},
		{"confirmed since", "aa", p.Fingerprint(), "aa", false},
		{"another gate was confirmed", "aa", other.Fingerprint(), "aa", true},
	} {
		s := Policies{Dir: t.TempDir()}
		if err := s.Approve("o/r", p, now, c.firstUse); err != nil {
			t.Fatal(err)
		}
		if c.confirmed != "" {
			if err := s.Confirm("o/r", p.Dir, c.confirmed); err != nil {
				t.Fatal(err)
			}
		}
		got, err := s.Withdraw("o/r", p.Dir, c.nonce)
		if err != nil || got != c.want {
			t.Errorf("%s: withdrawn = %v, %v; want %v", c.name, got, err, c.want)
		}
		want := PolicySame
		if c.want {
			want = PolicyNew
		}
		if st, _, err := s.Check("o/r", p); err != nil || st != want {
			t.Errorf("%s: status %v, %v; want %v", c.name, st, err, want)
		}
	}
	s := Policies{Dir: t.TempDir()}
	if got, err := s.Withdraw("o/r", "", "aa"); got || err != nil {
		t.Errorf("nothing approved: %v, %v", got, err)
	}
	if err := s.Confirm("o/r", "", p.Fingerprint()); err != nil {
		t.Errorf("nothing approved: %v", err)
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
	if err := s.Approve("o/r", p, time.Now(), ""); err != nil {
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
