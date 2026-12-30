package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/camilbenameur/gatehaul/internal/out"
)

// standInEnv makes a copy of this test binary named gh answer as gh does for a
// repository without any codespace.
const standInEnv = "GATEHAUL_TEST_GH"

func TestMain(m *testing.M) {
	if os.Getenv(standInEnv) != "" && strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe") == "gh" {
		fmt.Println("[]")
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// useStandInGH leaves PATH with nothing but the stand-in, so that the real gh
// cannot be reached.
func useStandInGH(t *testing.T) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	gh := filepath.Join(dir, "gh")
	if runtime.GOOS == "windows" {
		gh += ".exe"
	}
	src, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst, err := os.OpenFile(gh, os.O_CREATE|os.O_WRONLY, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		t.Fatal(err)
	}
	if err := dst.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv(standInEnv, "1")
}

// Without a terminal, up answers with the command to confirm, which shows the
// options it was called with.
func TestUpPassesItsFlagsOn(t *testing.T) {
	useStandInGH(t)
	t.Setenv("GATEHAUL_CACHE_DIR", t.TempDir())
	t.Setenv("GATEHAUL_NEXT", "gatehaul")
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	stdin := os.Stdin
	os.Stdin = null
	t.Cleanup(func() { os.Stdin = stdin; _ = null.Close() })

	code, _, stderr := call("up", "--repo", "o/r", "-n", "2", "--machine", "m4", "--devcontainer-path", "a/devcontainer.json", "--max", "3")
	const want = "Fix: gatehaul up --repo o/r -n 2 --yes --machine m4 --devcontainer-path a/devcontainer.json --max 3\n"
	if code != out.ExitInfra || !strings.Contains(stderr, want) {
		t.Errorf("code %d, stderr %q, want %q", code, stderr, want)
	}
}
