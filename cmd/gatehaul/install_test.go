package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeGh stands in for gh on PATH and fails on any call it does not expect. In
// particular, "attestation verify" succeeds only when it is asked for this
// repository, its release workflow and the tag being installed.
const fakeGh = `#!/usr/bin/env bash
R=camilbenameur/gatehaul
case "$*" in
  "release list -R $R --limit 1 --json tagName --jq .[0].tagName") echo "$FAKE_TAG" ;;
  "release download $FAKE_TAG -R $R -D "*" -p $FAKE_ASSET -p SHA256SUMS") cp "$FAKE_RELEASE/$FAKE_ASSET" "$FAKE_RELEASE/SHA256SUMS" "$7" ;;
  "attestation verify --help") [ "$FAKE_VERIFY" != unsupported ] ;;
  "attestation verify "*"/$FAKE_ASSET --repo $R --signer-workflow $R/.github/workflows/release.yml --source-ref refs/tags/$FAKE_TAG")
    [ "$FAKE_VERIFY" = pass ] || { echo "fake gh: signature does not match" >&2; exit 1; } ;;
  *) echo "fake gh: unscripted call: $*" >&2; exit 1 ;;
esac
`

// overlappingChmod stands in for chmod on PATH: its first call runs a second
// installer to its end, as if the two had been started together.
const overlappingChmod = `#!/usr/bin/env bash
if mkdir "$FAKE_RELEASE/second" 2>/dev/null; then
  bash ../../skills/gatehaul/scripts/install.sh "$FAKE_TAG" || exit
fi
exec "$REAL_CHMOD" "$@"
`

// TestInstallChecksProvenance runs the real installer: a file whose build
// provenance does not verify is neither installed nor run.
func TestInstallChecksProvenance(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the name bash may resolve to something else on Windows")
	}
	realChmod, err := exec.LookPath("chmod")
	if err != nil {
		t.Fatal(err)
	}
	const noted = "relying on the checksum"
	for _, tc := range []struct {
		name    string
		tag     string // the release that is installed
		newest  bool   // no argument: the tag comes from the list of releases
		verify  string // what gh attestation verify answers: pass, fail or unsupported
		require string // GATEHAUL_REQUIRE_ATTESTATION
		overlap bool   // a second installer runs in the middle of this one
		install bool
		says    string
	}{
		{name: "verified", tag: "v0.1.0-alpha.5", verify: "pass", install: true, says: "provenance verified"},
		{name: "verified, with another installer at the same time", tag: "v0.1.0-alpha.5", verify: "pass", overlap: true, install: true, says: "provenance verified"},
		{name: "not verified", tag: "v0.1.0-alpha.5", verify: "fail", says: "signature does not match"},
		{name: "not verified, opted out", tag: "v0.1.0-alpha.5", verify: "fail", require: "0", install: true, says: noted},
		// The first four releases have no attestation, but only a person who names one gets it.
		{name: "release without attestation", tag: "v0.1.0-alpha.4", verify: "fail", install: true, says: noted},
		{name: "release without attestation, required", tag: "v0.1.0-alpha.4", verify: "fail", require: "1", says: "signature does not match"},
		{name: "release without attestation as the newest", tag: "v0.1.0-alpha.4", newest: true, verify: "fail", says: "signature does not match"},
		{name: "a later release with a similar name", tag: "v0.1.0-alpha.40", verify: "fail", says: "signature does not match"},
		{name: "gh cannot verify", tag: "v0.1.0-alpha.5", verify: "unsupported", install: true, says: noted},
		{name: "gh cannot verify, required", tag: "v0.1.0-alpha.5", verify: "unsupported", require: "1", says: "no 'attestation' command"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(name, content string) {
				t.Helper()
				path := filepath.Join(dir, name)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			asset := fmt.Sprintf("gatehaul_%s_%s_%s", tc.tag, runtime.GOOS, runtime.GOARCH)
			binary := "#!/bin/sh\necho RELEASED BINARY RAN\n"
			write("path/gh", fakeGh)
			if tc.overlap {
				write("path/chmod", overlappingChmod)
			}
			write("release/"+asset, binary)
			write("release/SHA256SUMS", fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(binary)), asset))

			args := []string{"../../skills/gatehaul/scripts/install.sh"}
			if !tc.newest {
				args = append(args, tc.tag)
			}
			cmd := exec.Command("bash", args...)
			cmd.Env = append(os.Environ(),
				"PATH="+filepath.Join(dir, "path")+string(os.PathListSeparator)+os.Getenv("PATH"),
				"HOME="+filepath.Join(dir, "home"),
				"GATEHAUL_BIN_DIR="+filepath.Join(dir, "bin"),
				"GATEHAUL_REQUIRE_ATTESTATION="+tc.require,
				"FAKE_TAG="+tc.tag, "FAKE_ASSET="+asset, "FAKE_RELEASE="+filepath.Join(dir, "release"), "FAKE_VERIFY="+tc.verify,
				"REAL_CHMOD="+realChmod,
			)
			raw, err := cmd.CombinedOutput()
			out := string(raw)
			if (err == nil) != tc.install {
				t.Errorf("error = %v, want installed = %v", err, tc.install)
			}
			if ran := strings.Contains(out, "RELEASED BINARY RAN"); ran != tc.install {
				t.Errorf("the downloaded file ran = %v, want %v", ran, tc.install)
			}
			if _, statErr := os.Stat(filepath.Join(dir, "bin")); (statErr == nil) != tc.install {
				t.Errorf("stat of the install directory: %v, want installed = %v", statErr, tc.install)
			}
			if left, _ := filepath.Glob(filepath.Join(dir, "bin", ".*")); len(left) > 0 {
				t.Errorf("the installer left %q behind", left)
			}
			if !strings.Contains(out, tc.says) {
				t.Errorf("the output does not say %q", tc.says)
			}
			if !tc.install && !strings.Contains(out, "\nFix: ") {
				t.Errorf("the failure has no Fix: line")
			}
			if t.Failed() {
				t.Logf("output:\n%s", out)
			}
		})
	}
}
