package ctl

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/camilbenameur/gatehaul/internal/out"
)

func TestDownDeletesAHostWhoseDiskIsFull(t *testing.T) {
	e := newE2E(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c, stdout, stderr := e.controller()
	if code := c.Run(ctx, RunOptions{Prio: DefaultPrio, Timeout: time.Minute, Block: time.Minute, Cmd: []string{"true"}}); code != out.ExitOK {
		t.Fatalf("run: exit %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}
	// A file size limit of 0 fails like a full disk.
	rc := filepath.Join(t.TempDir(), "full.sh")
	if err := os.WriteFile(rc, []byte("trap '' XFSZ\nulimit -f 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.backend.SetEnv("BASH_ENV=" + rc)
	c, stdout, stderr = e.controller()
	if code := c.Down(ctx, DownOptions{Delete: true}); code != out.ExitOK || !strings.Contains(stdout.String(), "gatehaul-1: deleted") {
		t.Fatalf("down --delete: exit %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}
}
