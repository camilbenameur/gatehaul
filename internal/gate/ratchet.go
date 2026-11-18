package gate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/camilbenameur/gatehaul/internal/ghx"
)

// RefPrefix is where the ratchets live, in the local repository (docs/SPEC.md
// §2). A ref that points at a blob is legal in git, and nothing here leaves
// the laptop: gatehaul never pushes it.
const RefPrefix = "refs/gatehaul/ratchet/"

const (
	gitTimeout = 30 * time.Second
	zeroOID    = "0000000000000000000000000000000000000000"
	casTries   = 4
)

// Mark is the content of a ratchet: the number of tests a green gate executed,
// and the commit that proved it.
type Mark struct {
	Tests int    `json:"tests"`
	SHA   string `json:"sha,omitempty"`
}

// Key is the ratchet key of a branch (job.BranchKey of its full ref) and the
// directory a gate ran in (--cd). Two gates of one repository count different
// tests, so each directory has its own ratchet.
func Key(branchKey, dir string) string {
	if dir == "" {
		return branchKey
	}
	sum := sha256.Sum256([]byte(dir))
	return branchKey + "-" + hex.EncodeToString(sum[:])[:8]
}

// Ratchets reads and raises the ratchets of the repository at Dir.
type Ratchets struct {
	Runner ghx.Runner
	Dir    string
}

func (r Ratchets) git(ctx context.Context, stdin []byte, args ...string) (ghx.Result, error) {
	argv := append([]string{"git", "-C", r.Dir}, args...)
	var in io.Reader
	if stdin != nil {
		in = bytes.NewReader(stdin)
	}
	return r.Runner.Run(ctx, argv, in, gitTimeout)
}

// Read returns the mark stored under key and the object id that holds it. ok
// is false when there is none. A ref that exists but holds something else than
// a mark is an error, never a missing ratchet: silently starting again from 0
// would lower the bar.
func (r Ratchets) Read(ctx context.Context, key string) (m Mark, oid string, ok bool, err error) {
	ref := RefPrefix + key
	res, err := r.git(ctx, nil, "rev-parse", "--verify", "--quiet", "--end-of-options", ref)
	if err != nil {
		return Mark{}, "", false, err
	}
	if !res.OK() {
		return Mark{}, "", false, nil
	}
	oid = strings.TrimSpace(string(res.Stdout))
	res, err = r.git(ctx, nil, "cat-file", "blob", oid)
	if err != nil {
		return Mark{}, "", false, err
	}
	if !res.OK() {
		return Mark{}, "", false, fmt.Errorf("%s does not point at a blob: %s", ref, strings.TrimSpace(string(res.Stderr)))
	}
	if err := json.Unmarshal(res.Stdout, &m); err != nil || m.Tests < 0 {
		return Mark{}, "", false, fmt.Errorf("%s holds an unreadable ratchet", ref)
	}
	return m, oid, true, nil
}

// Floor is the count a gate on this branch must reach. The ratchet of the
// branch itself is the one that counts once it exists; a branch that has none
// yet starts from the largest ratchet of its bases (the branches it grew
// from). The first green gate writes the branch's own ratchet, so a drop that
// a person accepts on the branch lowers the branch and nothing else.
func (r Ratchets) Floor(ctx context.Context, key string, baseKeys ...string) (int, error) {
	if m, _, ok, err := r.Read(ctx, key); err != nil || ok {
		return m.Tests, err
	}
	floor := 0
	for _, k := range baseKeys {
		m, _, ok, err := r.Read(ctx, k)
		if err != nil {
			return 0, err
		}
		if ok {
			floor = max(floor, m.Tests)
		}
	}
	return floor, nil
}

// Set stores mark under key by compare-and-swap: git update-ref <ref> <new>
// <old>, where <old> is what Set read. A concurrent gate that moved the ref in
// between wins, and Set reads again: it never lowers a ratchet that someone
// else raised, unless lower is true (an accepted drop).
func (r Ratchets) Set(ctx context.Context, key string, mark Mark, lower bool) error {
	body, err := json.Marshal(mark)
	if err != nil {
		return err
	}
	ref := RefPrefix + key
	for range casTries {
		cur, oid, ok, err := r.Read(ctx, key)
		if err != nil {
			return err
		}
		if ok && cur.Tests == mark.Tests && cur.SHA == mark.SHA {
			return nil
		}
		if ok && !lower && cur.Tests >= mark.Tests {
			return nil
		}
		res, err := r.git(ctx, append(body, '\n'), "hash-object", "-w", "--stdin")
		if err != nil {
			return err
		}
		if !res.OK() {
			return fmt.Errorf("git hash-object: %s", strings.TrimSpace(string(res.Stderr)))
		}
		blob := strings.TrimSpace(string(res.Stdout))
		old := zeroOID
		if ok {
			old = oid
		}
		res, err = r.git(ctx, nil, "update-ref", "--no-deref", ref, blob, old)
		if err != nil {
			return err
		}
		if res.OK() {
			return nil
		}
		// The ref moved since Read: loop and decide again from what is there.
	}
	return errors.New("the ratchet kept changing under us; run the gate again")
}
