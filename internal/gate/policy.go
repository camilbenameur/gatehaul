package gate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// Policy is what defines a gate: running another command, another parser or
// another directory is another gate.
type Policy struct {
	Parser  string `json:"parser"`
	Command string `json:"command"`
	Dir     string `json:"dir,omitempty"`
}

// Fingerprint identifies the policy.
func (p Policy) Fingerprint() string {
	h := sha256.New()
	fmt.Fprintf(h, "gatehaul-gate-policy-v1\x00%s\x00%s\x00%s", p.Parser, p.Command, p.Dir)
	return hex.EncodeToString(h.Sum(nil))
}

// Approval is the policy a person (or the first run) approved for a gate.
//
// FirstUse is the nonce of the job that approved the policy by being the first
// to use it. It is there until a gate of that policy is green or a person
// accepts it (Confirm), and while it is there that job alone can withdraw the
// approval (Withdraw).
type Approval struct {
	Policy
	Repo        string `json:"repo"`
	Fingerprint string `json:"fingerprint"`
	ApprovedAt  string `json:"approved_at"`
	FirstUse    string `json:"first_use,omitempty"`
}

// Policies keeps the approved policies in the local cache, one file per
// repository and directory: gates/<hash>.json under Dir. Its methods do not
// lock: a caller that reads then writes holds a lock on Dir.
type Policies struct {
	Dir string
}

// Status of a policy against the approved one.
type Status int

const (
	PolicyNew     Status = iota // first use: nothing approved yet
	PolicySame                  // the approved policy
	PolicyChanged               // another policy than the approved one
)

func (s Policies) path(repo, dir string) string {
	sum := sha256.Sum256([]byte(repo + "\x00" + dir))
	return filepath.Join(s.Dir, "gates", hex.EncodeToString(sum[:])[:16]+".json")
}

// load reads the approval of the gate of repo in dir; ok is false when there
// is none.
func (s Policies) load(repo, dir string) (a Approval, ok bool, err error) {
	b, err := os.ReadFile(s.path(repo, dir))
	if errors.Is(err, fs.ErrNotExist) {
		return a, false, nil
	}
	if err != nil {
		return a, false, err
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return a, false, fmt.Errorf("the approved gate policy %s is unreadable: %w", s.path(repo, dir), err)
	}
	// An older version recorded a default command typed by hand as "auto".
	if a.Fingerprint == a.Policy.Fingerprint() {
		a.Parser = ParserOf(a.Parser, a.Command)
		a.Fingerprint = a.Policy.Fingerprint()
	}
	return a, true, nil
}

// Check compares p with what was approved for repo and p.Dir. The approved
// policy is returned for a changed one, so that the message can name it.
func (s Policies) Check(repo string, p Policy) (Status, Approval, error) {
	a, ok, err := s.load(repo, p.Dir)
	switch {
	case err != nil:
		return 0, a, err
	case !ok:
		return PolicyNew, a, nil
	case a.Fingerprint == p.Fingerprint():
		return PolicySame, a, nil
	}
	return PolicyChanged, a, nil
}

// Approve records p as the policy of the gate of repo in p.Dir. firstUse is the
// nonce of the job that is the first to use it, or "" when a person approves.
func (s Policies) Approve(repo string, p Policy, now time.Time, firstUse string) error {
	return s.save(Approval{Policy: p, Repo: repo, Fingerprint: p.Fingerprint(), ApprovedAt: now.UTC().Format(time.RFC3339), FirstUse: firstUse})
}

// Confirm makes the approval of the policy fingerprint final: a gate of it was
// green, or a person accepted it. It can no longer be withdrawn.
func (s Policies) Confirm(repo, dir, fingerprint string) error {
	a, ok, err := s.load(repo, dir)
	if err != nil || !ok || a.FirstUse == "" || a.Fingerprint != fingerprint {
		return err
	}
	a.FirstUse = ""
	return s.save(a)
}

// Withdraw forgets the approval that the job with this nonce made by being the
// first to use its gate, and reports whether it did. Every other approval
// stays: one that a person gave, one that was confirmed since, and one that
// another job made.
func (s Policies) Withdraw(repo, dir, nonce string) (bool, error) {
	a, ok, err := s.load(repo, dir)
	if err != nil || !ok || nonce == "" || a.FirstUse != nonce {
		return false, err
	}
	if err := os.Remove(s.path(repo, dir)); err != nil {
		return false, err
	}
	return true, nil
}

func (s Policies) save(a Approval) error {
	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	path := s.path(a.Repo, a.Dir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "policy.*.tmp")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(append(b, '\n'))
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(tmp.Name())
		return werr
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return nil
}
