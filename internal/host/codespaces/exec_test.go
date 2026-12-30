package codespaces

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/camilbenameur/gatehaul/internal/host"
	"github.com/camilbenameur/gatehaul/internal/out"
)

// A copy of this test binary named gh answers with these, when standInEnv is
// set.
const (
	standInEnv = "GATEHAUL_TEST_GH"
	stdoutEnv  = "GATEHAUL_TEST_GH_STDOUT"
	stderrEnv  = "GATEHAUL_TEST_GH_STDERR"
	exitEnv    = "GATEHAUL_TEST_GH_EXIT"
)

func TestMain(m *testing.M) {
	if os.Getenv(standInEnv) != "" && strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe") == "gh" {
		fmt.Fprint(os.Stdout, os.Getenv(stdoutEnv))
		fmt.Fprint(os.Stderr, os.Getenv(stderrEnv))
		code, _ := strconv.Atoi(os.Getenv(exitEnv))
		os.Exit(code)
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

// Exec decides what stderr is: gh's own account of a failure while nothing
// reached stdout, the output of the remote script once something did.
func TestExecReadsStderrAsGHsOnlyWhenStdoutIsEmpty(t *testing.T) {
	useStandInGH(t)
	const noSSH = "error getting ssh server details: failed to start SSH server: Please check if an SSH server is installed in the container.\n"
	const gone = "error getting codespace: codespace not found\n"
	cases := []struct {
		name, stdout, stderr string
		exit                 int
		fails, permanent     bool
		code                 out.Code // "" means no *out.Error
	}{
		{"no SSH server", "", noSSH, 1, true, false, out.CodeHostUnreachable},
		{"deleted codespace", "", gone, 1, true, true, out.CodeHostGone},
		{"the script ran, then ssh broke", "HELLO\n", gone, 255, true, false, ""},
		{"the script ran and failed", "HELLO\n", gone, 1, false, false, ""},
	}
	for _, c := range cases {
		t.Setenv(stdoutEnv, c.stdout)
		t.Setenv(stderrEnv, c.stderr)
		t.Setenv(exitEnv, strconv.Itoa(c.exit))
		tr := &transport{name: "cs-1", ghHost: "github.com", sem: make(chan struct{}, 1)}
		var got strings.Builder
		err := tr.Exec(context.Background(), strings.NewReader(""), &got)
		if got.String() != c.stdout {
			t.Errorf("%s: stdout = %q, want %q", c.name, got.String(), c.stdout)
		}
		if (err != nil) != c.fails {
			t.Errorf("%s: err = %v, want a failure: %v", c.name, err, c.fails)
			continue
		}
		if host.IsPermanent(err) != c.permanent {
			t.Errorf("%s: permanent = %v, want %v", c.name, !c.permanent, c.permanent)
		}
		var code out.Code
		var oe *out.Error
		if errors.As(err, &oe) {
			code = oe.Code
		}
		if code != c.code {
			t.Errorf("%s: code %q, want %q (%v)", c.name, code, c.code, err)
		}
	}
}
