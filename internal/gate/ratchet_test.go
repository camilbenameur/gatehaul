package gate

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/camilbenameur/gatehaul/internal/ghx"
)

// newRepo is a real git repository in a temporary directory.
func newRepo(t *testing.T) Ratchets {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on PATH")
	}
	dir := t.TempDir()
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	return Ratchets{Runner: ghx.ExecRunner{}, Dir: dir}
}

func gitOut(t *testing.T, r Ratchets, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", r.Dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestRatchetStartsEmptyAndIsStoredAsARef(t *testing.T) {
	r, ctx := newRepo(t), context.Background()
	if _, _, ok, err := r.Read(ctx, "main-abc123"); ok || err != nil {
		t.Fatalf("Read on a new repository = ok %v, err %v", ok, err)
	}
	if err := r.Set(ctx, "main-abc123", Mark{Tests: 12, SHA: "deadbeef"}, false); err != nil {
		t.Fatal(err)
	}
	m, _, ok, err := r.Read(ctx, "main-abc123")
	if err != nil || !ok || m.Tests != 12 || m.SHA != "deadbeef" {
		t.Fatalf("Read = %+v, ok %v, err %v", m, ok, err)
	}
	// It is a real ref under refs/gatehaul/ratchet/, to a blob that git keeps.
	if got := gitOut(t, r, "for-each-ref", "--format=%(refname) %(objecttype)", "refs/gatehaul/"); got != "refs/gatehaul/ratchet/main-abc123 blob" {
		t.Fatalf("refs = %q", got)
	}
	if got := gitOut(t, r, "cat-file", "blob", "refs/gatehaul/ratchet/main-abc123"); !strings.Contains(got, `"tests":12`) {
		t.Fatalf("blob = %q", got)
	}
}

func TestRatchetNeverGoesDownWithoutApproval(t *testing.T) {
	r, ctx := newRepo(t), context.Background()
	for _, n := range []int{10, 14, 11} {
		if err := r.Set(ctx, "k", Mark{Tests: n}, false); err != nil {
			t.Fatal(err)
		}
	}
	if m, _, _, _ := r.Read(ctx, "k"); m.Tests != 14 {
		t.Fatalf("ratchet = %d after 10, 14, 11: it must stay at 14", m.Tests)
	}
	if err := r.Set(ctx, "k", Mark{Tests: 11}, true); err != nil {
		t.Fatal(err)
	}
	if m, _, _, _ := r.Read(ctx, "k"); m.Tests != 11 {
		t.Fatalf("ratchet = %d after an accepted drop to 11", m.Tests)
	}
}

func TestRatchetCompareAndSwapLosesToAConcurrentRaise(t *testing.T) {
	r, ctx := newRepo(t), context.Background()
	if err := r.Set(ctx, "k", Mark{Tests: 5}, false); err != nil {
		t.Fatal(err)
	}
	// Another gate moves the ref between our read and our update-ref.
	raced := false
	r.Runner = hookRunner{Runner: r.Runner, before: func(argv []string) {
		if !raced && len(argv) > 3 && argv[3] == "update-ref" {
			raced = true
			if err := (Ratchets{Runner: ghx.ExecRunner{}, Dir: r.Dir}).Set(ctx, "k", Mark{Tests: 20}, false); err != nil {
				t.Error(err)
			}
		}
	}}
	if err := r.Set(ctx, "k", Mark{Tests: 8}, false); err != nil {
		t.Fatal(err)
	}
	if !raced {
		t.Fatal("the race did not happen")
	}
	if m, _, _, _ := r.Read(ctx, "k"); m.Tests != 20 {
		t.Fatalf("ratchet = %d: the swap must not overwrite the concurrent 20 with 8", m.Tests)
	}
}

func TestRatchetRefusesAnUnreadableRefInsteadOfStartingFromZero(t *testing.T) {
	r, ctx := newRepo(t), context.Background()
	blob := gitOutIn(t, r, "not json\n", "hash-object", "-w", "--stdin")
	gitOut(t, r, "update-ref", RefPrefix+"bad", blob)
	if _, _, _, err := r.Read(ctx, "bad"); err == nil || !strings.Contains(err.Error(), "unreadable") {
		t.Fatalf("error = %v, want an unreadable ratchet", err)
	}
	if err := r.Set(ctx, "bad", Mark{Tests: 3}, false); err == nil {
		t.Fatal("Set must not overwrite a ref it cannot read")
	}
}

func TestFloorIsTheBranchRatchetOrElseTheLargestOfItsBases(t *testing.T) {
	r, ctx := newRepo(t), context.Background()
	for k, n := range map[string]int{"main": 12, "master": 9, "feature": 7} {
		if err := r.Set(ctx, k, Mark{Tests: n}, false); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name string
		key  string
		want int
	}{
		{"a new branch starts from the largest base", "fresh", 12},
		{"the branch's own ratchet wins once it exists, even below its base", "feature", 7},
		{"nothing stored anywhere", "fresh2", 0},
	}
	for _, tc := range tests {
		bases := []string{"main", "master"}
		if tc.want == 0 {
			bases = []string{"absent"}
		}
		got, err := r.Floor(ctx, tc.key, bases...)
		if err != nil || got != tc.want {
			t.Errorf("%s: Floor = %d, %v; want %d", tc.name, got, err, tc.want)
		}
	}
}

func TestKeySeparatesDirectories(t *testing.T) {
	if Key("main-abc123", "") != "main-abc123" {
		t.Fatal("the root gate uses the plain branch key")
	}
	a, b := Key("main-abc123", "api"), Key("main-abc123", "web")
	if a == b || a == "main-abc123" || !strings.HasPrefix(a, "main-abc123-") {
		t.Fatalf("keys %q and %q must differ from each other and from the root's", a, b)
	}
}
