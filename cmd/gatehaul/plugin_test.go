package main

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/camilbenameur/gatehaul/internal/ctl"
	"github.com/camilbenameur/gatehaul/internal/job"
)

// The repository is also a Claude Code plugin and marketplace. These tests keep
// its manifests and its skill consistent with the CLI.

func readRepoFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile("../../" + path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPluginManifests(t *testing.T) {
	var plugin struct {
		Name    string `json:"name"`
		Version string `json:"version"`
		License string `json:"license"`
	}
	if err := json.Unmarshal(readRepoFile(t, ".claude-plugin/plugin.json"), &plugin); err != nil {
		t.Fatalf("plugin.json: %v", err)
	}
	if plugin.Name != "gatehaul" || plugin.Version == "" || plugin.License != "Apache-2.0" {
		t.Errorf("plugin.json: name %q, version %q, license %q", plugin.Name, plugin.Version, plugin.License)
	}

	var market struct {
		Name    string `json:"name"`
		Plugins []struct {
			Name   string `json:"name"`
			Source string `json:"source"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(readRepoFile(t, ".claude-plugin/marketplace.json"), &market); err != nil {
		t.Fatalf("marketplace.json: %v", err)
	}
	if market.Name != "gatehaul" || len(market.Plugins) != 1 || market.Plugins[0].Name != "gatehaul" || market.Plugins[0].Source != "./" {
		t.Errorf("marketplace.json must list the plugin at the repository root: %+v", market)
	}

	// The skill teaches the commands of the CLI released with it, so it must
	// send a user whose CLI is older to the installer.
	need := "needs gatehaul v" + plugin.Version + " or later"
	if !strings.Contains(string(readRepoFile(t, "skills/gatehaul/SKILL.md")), need) {
		t.Errorf("SKILL.md does not say %q, the version of plugin.json", need)
	}
}

func TestSkillFrontmatter(t *testing.T) {
	text := string(readRepoFile(t, "skills/gatehaul/SKILL.md"))
	rest, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		t.Fatal("SKILL.md must start with a YAML frontmatter")
	}
	front, _, ok := strings.Cut(rest, "\n---\n")
	if !ok {
		t.Fatal("SKILL.md frontmatter is not closed")
	}
	fields := map[string]string{}
	for _, line := range strings.Split(front, "\n") {
		key, value, ok := strings.Cut(line, ": ")
		if !ok {
			t.Fatalf("frontmatter line %q is not key: value", line)
		}
		fields[key] = value
	}
	// Keys outside this set are refused when the skill is uploaded outside
	// Claude Code.
	portable := map[string]bool{"name": true, "description": true, "license": true, "compatibility": true, "metadata": true, "allowed-tools": true}
	for key := range fields {
		if !portable[key] {
			t.Errorf("frontmatter key %q is not portable", key)
		}
	}
	if fields["name"] != "gatehaul" {
		t.Errorf("name = %q, want gatehaul", fields["name"])
	}
	if d := fields["description"]; d == "" || len(d) > 1536 {
		t.Errorf("description must be set and at most 1536 characters, has %d", len(d))
	}

	// These run without a permission prompt. The commands that create or delete
	// a codespace, start or retry a patch (gen, apply) or approve a gate must
	// ask. wait writes to the working tree too, since it applies the patch of a
	// gen that has finished, but it never widens what that gen was allowed.
	var allowed []string
	for _, cmd := range []string{"doctor", "version", "run", "wait", "log", "status", "queue", "cancel"} {
		allowed = append(allowed, "Bash(gatehaul "+cmd+" *)")
	}
	// The installer runs unasked for the newest release only: with an argument
	// it can install one that has no build provenance.
	allowed = append(allowed, "Bash(${CLAUDE_SKILL_DIR}/scripts/install.sh)", "Bash(bash ${CLAUDE_SKILL_DIR}/scripts/install.sh)")
	if got := strings.Split(fields["allowed-tools"], ", "); !slices.Equal(got, allowed) {
		t.Errorf("allowed-tools = %q, want %q", got, allowed)
	}
}

// TestSkillKeepsBuildsFromSource: "go build" in a checkout records a
// pseudo-version, v0.0.0-<date>-<commit> in a clone without tags. Read as a
// release it is older than any other, and the installer would replace it.
func TestSkillKeepsBuildsFromSource(t *testing.T) {
	pseudo := regexp.MustCompile("`v0\\.0\\.0-[0-9]{14}-[0-9a-f]{12}`")
	stated := slices.ContainsFunc(strings.Split(string(readRepoFile(t, "skills/gatehaul/SKILL.md")), "\n"), func(line string) bool {
		return strings.Contains(line, "Run `gatehaul version`") && strings.Contains(line, "`dev`") && strings.Contains(line, "`+dirty`") && pseudo.MatchString(line)
	})
	if !stated {
		t.Error("the version step of SKILL.md does not say what a build from source prints: dev, a pseudo-version or +dirty")
	}
}

// TestProvenanceConditionIsStated: with a gh that has no "attestation" command
// the installer checks the checksum alone, so the README must not promise more.
func TestProvenanceConditionIsStated(t *testing.T) {
	promises := 0
	for i, line := range strings.Split(string(readRepoFile(t, "README.md")), "\n") {
		if !strings.Contains(line, "install") || !strings.Contains(line, "build provenance") {
			continue
		}
		promises++
		if !strings.Contains(line, "when your `gh` can") {
			t.Errorf("README.md:%d promises the check of the build provenance without its condition: %s", i+1, line)
		}
	}
	if promises == 0 {
		t.Error("README.md no longer says what the installer checks")
	}
}

// TestIdleShutdownIsStated: a job outlives the agent only until GitHub stops an
// idle codespace, and the reader must learn it where the promise is made.
func TestIdleShutdownIsStated(t *testing.T) {
	limit := fmt.Sprintf("%d minutes", int(ctl.DefaultIdleTimeout.Minutes()))
	for _, path := range []string{"README.md", "skills/gatehaul/SKILL.md"} {
		stated := slices.ContainsFunc(strings.Split(string(readRepoFile(t, path)), "\n"), func(line string) bool {
			return strings.Contains(line, "idle timeout") && strings.Contains(line, limit)
		})
		if !stated {
			t.Errorf("%s has no line with the idle timeout and its %s", path, limit)
		}
	}
}

// TestOlderReleasesRefuseLessIsStated: the skill and the threat model are read
// from main, also with a released CLI that applies some of the paths they list
// as refused. The list must say so where it is made.
func TestOlderReleasesRefuseLessIsStated(t *testing.T) {
	for _, path := range []string{"skills/gatehaul/SKILL.md", "docs/threat-model.md"} {
		stated := slices.ContainsFunc(strings.Split(string(readRepoFile(t, path)), "\n- "), func(item string) bool {
			return strings.Contains(item, ".github/actions/") && strings.Contains(item, "v0.1.0-alpha.5")
		})
		if !stated {
			t.Errorf("%s does not say, with the list of refused paths, that releases up to v0.1.0-alpha.5 refuse less", path)
		}
	}
}

// TestUnreadRatchetIsStated: releases up to v0.1.0-alpha.5 stored the ratchet
// of a ref given by name under git's "--end-of-options". It is not read any
// more, so a lower test count can pass once: the specification must say it.
func TestUnreadRatchetIsStated(t *testing.T) {
	old := "refs/gatehaul/ratchet/" + job.BranchKey("--end-of-options")
	if !strings.Contains(string(readRepoFile(t, "docs/SPEC.md")), old) {
		t.Errorf("docs/SPEC.md does not name %s, the ratchet that is no longer read", old)
	}
}

// TestSkillUsesOnlyImplementedCommands keeps the skill from teaching a command
// that the CLI does not have yet.
func TestSkillUsesOnlyImplementedCommands(t *testing.T) {
	text := string(readRepoFile(t, "skills/gatehaul/SKILL.md"))
	implemented := map[string]bool{"doctor": true, "version": true, "help": true, "up": true, "down": true, "run": true, "gen": true, "apply": true, "wait": true, "log": true, "status": true, "queue": true, "cancel": true, "gate": true}
	for _, m := range regexp.MustCompile("`gatehaul ([a-z]+)").FindAllStringSubmatch(text, -1) {
		if planned[m[1]] || !implemented[m[1]] {
			t.Errorf("SKILL.md uses gatehaul %s, which is not implemented", m[1])
		}
	}
}
