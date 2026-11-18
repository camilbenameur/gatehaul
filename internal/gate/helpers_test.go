package gate

import (
	"context"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/camilbenameur/gatehaul/internal/ghx"
)

// hookRunner calls before with the argv of each command, then runs it.
type hookRunner struct {
	ghx.Runner
	before func(argv []string)
}

func (h hookRunner) Run(ctx context.Context, argv []string, stdin io.Reader, timeout time.Duration) (ghx.Result, error) {
	h.before(argv)
	return h.Runner.Run(ctx, argv, stdin, timeout)
}

func gitOutIn(t *testing.T, r Ratchets, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", r.Dir}, args...)...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// shellPath is the absolute path of a file of the package, quoted for bash.
func shellPath(t *testing.T, rel string) string {
	t.Helper()
	abs, err := filepath.Abs(rel)
	if err != nil {
		t.Fatal(err)
	}
	return "'" + strings.ReplaceAll(abs, "'", `'\''`) + "'"
}
