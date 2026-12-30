package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/camilbenameur/gatehaul/internal/job"
	"github.com/camilbenameur/gatehaul/internal/out"
	"github.com/camilbenameur/gatehaul/internal/runner"
)

// A next: line is run as written, from the directory of the call: it repeats
// the -C and --repo without which it would look at another repository. The
// ended job is read from the cache, so neither git nor gh runs.
func TestNextLinesRepeatTheDirectoryAndTheRepository(t *testing.T) {
	const id = "1-01JB0000000000000000000001"
	cacheDir, dir := t.TempDir(), t.TempDir()
	t.Setenv("GATEHAUL_CACHE_DIR", cacheDir)
	t.Setenv("GATEHAUL_NEXT", "")
	c := job.NewCache(cacheDir)
	if err := c.SaveDispatch(job.Dispatch{ID: id, Repo: "o/r", Host: "gatehaul-1", HostNum: 1, Kind: runner.KindRun, Cmd: "false"}); err != nil {
		t.Fatal(err)
	}
	if err := c.SaveStatus(runner.JobStatus{Schema: 1, ID: id, State: string(job.Failed)}); err != nil {
		t.Fatal(err)
	}
	next := func() string {
		t.Helper()
		code, stdout, stderr := call("wait", "-C", dir, "--repo", "o/r", id)
		_, line, ok := strings.Cut(stdout, "\nnext: ")
		if code != out.ExitRed || !ok {
			t.Fatalf("wait: exit %d\nstdout %s\nstderr %s", code, stdout, stderr)
		}
		return strings.TrimSpace(line)
	}
	quoted := dir
	if filepath.Separator == '\\' {
		quoted = "'" + dir + "'" // a backslash is not a plain character for a shell
	}
	if got, want := next(), " log -C "+quoted+" --repo o/r "+id; !strings.HasSuffix(got, want) {
		t.Errorf("next: %s\nwant it to end with %q", got, want)
	}

	// A wrapper may read its arguments by position, and may set -C itself.
	t.Setenv("GATEHAUL_NEXT", "bash scripts/gatehaul.sh")
	if got, want := next(), "bash scripts/gatehaul.sh log "+id; got != want {
		t.Errorf("next: %s\nwant %s", got, want)
	}
}
