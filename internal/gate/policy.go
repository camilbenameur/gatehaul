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
type Approval struct {
	Policy
	Repo        string `json:"repo"`
	Fingerprint string `json:"fingerprint"`
	ApprovedAt  string `json:"approved_at"`
}

// Policies keeps the approved policies in the local cache, one file per
// repository and directory: gates/<hash>.json under Dir.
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

// Check compares p with what was approved for repo and p.Dir. The approved
// policy is returned for a changed one, so that the message can name it.
func (s Policies) Check(repo string, p Policy) (Status, Approval, error) {
	var a Approval
	b, err := os.ReadFile(s.path(repo, p.Dir))
	if errors.Is(err, fs.ErrNotExist) {
		return PolicyNew, a, nil
	}
	if err != nil {
		return 0, a, err
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return 0, a, fmt.Errorf("the approved gate policy %s is unreadable: %w", s.path(repo, p.Dir), err)
	}
	if a.Fingerprint == p.Fingerprint() {
		return PolicySame, a, nil
	}
	return PolicyChanged, a, nil
}

// Approve records p as the policy of the gate of repo in p.Dir.
func (s Policies) Approve(repo string, p Policy, now time.Time) error {
	a := Approval{Policy: p, Repo: repo, Fingerprint: p.Fingerprint(), ApprovedAt: now.UTC().Format(time.RFC3339)}
	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	path := s.path(repo, p.Dir)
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
