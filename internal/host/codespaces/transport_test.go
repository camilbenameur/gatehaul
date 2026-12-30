package codespaces

import (
	"context"
	"errors"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/camilbenameur/gatehaul/internal/host"
	"github.com/camilbenameur/gatehaul/internal/out"
)

func TestSSHArgv(t *testing.T) {
	want := []string{
		"gh", "codespace", "ssh", "-c", "cs-1", "--",
		"-T", "-o", "BatchMode=yes", "-o", "ForwardAgent=no", "-o", "ClearAllForwardings=yes",
		"-o", "ConnectTimeout=8", "-o", "ServerAliveInterval=15", "bash", "-s",
	}
	if got := SSHArgv("cs-1"); !reflect.DeepEqual(got, want) {
		t.Fatalf("SSHArgv:\n got %v\nwant %v", got, want)
	}
}

func TestTailBufferKeepsTheEnd(t *testing.T) {
	tb := &tailBuffer{max: 10}
	for _, s := range []string{"0123456789", "abc", "defghijklmnop"} {
		if n, err := tb.Write([]byte(s)); err != nil || n != len(s) {
			t.Fatalf("Write(%q) = %d, %v", s, n, err)
		}
	}
	if got := tb.String(); got != "ghijklmnop" {
		t.Fatalf("tail = %q, want the last 10 bytes", got)
	}
}

func TestPermanentFailuresAreNotRetriedAndKeepTheirFix(t *testing.T) {
	tr := &transport{name: "cs-1", ghHost: "github.com", sem: make(chan struct{}, 1)}
	cases := []struct {
		name   string
		err    error
		stderr string
		want   out.Code // "" means transient
	}{
		{"gh missing", exec.ErrNotFound, "", out.CodeGHMissing},
		{"not logged in", errors.New("exit status 1"), "To get started with GitHub CLI, please run:  gh auth login", out.CodeNotLoggedIn},
		{"scope", errors.New("exit status 1"), "HTTP 403: Resource not accessible; needs the codespace scope", out.CodeScopeMissing},
		{"rate limit", errors.New("exit status 1"), "getting full codespace details: HTTP 403: API rate limit exceeded for user ID 1. (https://api.github.com/user/codespaces/cs-1?internal=true&refresh=true)", out.CodeRateLimited},
		{"deleted codespace", errors.New("exit status 1"), "error getting codespace: codespace not found", out.CodeHostGone},
		{"waking", errors.New("exit status 255"), "ssh: connect to host: Connection refused", ""},
		{"nothing to say", errors.New("exit status 1"), "", ""},
	}
	for _, c := range cases {
		oe := tr.permanent(c.err, c.stderr)
		switch {
		case c.want == "" && oe != nil:
			t.Errorf("%s: classified as permanent (%s), want a retry", c.name, oe.Code)
		case c.want != "" && (oe == nil || oe.Code != c.want || oe.Fix == ""):
			t.Errorf("%s: got %+v, want code %s with a fix", c.name, oe, c.want)
		}
	}
}

// A codespace whose image has no SSH server fails like one that is still
// waking: it is retried, but the error that comes out names the cure.
func TestNoSSHServerIsRetriedAndKeepsItsFix(t *testing.T) {
	tr := &transport{name: "cs-1", ghHost: "github.com", sem: make(chan struct{}, 1)}
	const stderr = "a line that gh prints first\nerror getting ssh server details: failed to start SSH server: Please check if an SSH server is installed in the container."
	ee := tr.execError(errors.New("exit status 1"), stderr, true)
	if host.IsPermanent(ee) {
		t.Error("classified as permanent, want a retry")
	}
	var oe *out.Error
	if !errors.As(ee, &oe) || oe.Code != out.CodeHostUnreachable || oe.Exit != out.ExitInfra {
		t.Fatalf("err = %v, want host_unreachable", ee)
	}
	if !strings.Contains(oe.Message, "codespace cs-1: error getting ssh server details") {
		t.Errorf("message = %q", oe.Message)
	}
	for _, want := range []string{"ghcr.io/devcontainers/features/sshd:1", "gh codespace delete -c cs-1"} {
		if !strings.Contains(oe.Fix, want) {
			t.Errorf("fix %q lacks %q", oe.Fix, want)
		}
	}
	// gh may break the line before the reason, which then belongs to the message.
	const broken = "error getting ssh server details: failed to start SSH server:\r\n\r\nPlease check if an SSH server is installed in the container.\r\nMore advice."
	const want = "codespace cs-1: error getting ssh server details: failed to start SSH server: Please check if an SSH server is installed in the container."
	if !errors.As(tr.execError(errors.New("exit status 1"), broken, true), &oe) || !strings.HasSuffix(oe.Message, want) {
		t.Errorf("message = %q, want it to end with %q", oe.Message, want)
	}
	// Once the remote script has printed something, stderr is its own.
	if errors.As(tr.execError(errors.New("exit status 255"), stderr, false), &oe) {
		t.Error("the stderr of a script that ran was read as gh's")
	}
}

func TestExecWithACancelledContextIsAnExecError(t *testing.T) {
	tr := &transport{name: "cs-1", sem: make(chan struct{}, 1)}
	tr.sem <- struct{}{} // another call is in flight
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := tr.Exec(ctx, strings.NewReader(""), &strings.Builder{})
	var ee *host.ExecError
	if !errors.As(err, &ee) || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want a *host.ExecError wrapping context.Canceled", err)
	}
}
