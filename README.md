# gatehaul

[![ci](https://github.com/camilbenameur/gatehaul/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/camilbenameur/gatehaul/actions/workflows/ci.yml)
[![License: Apache-2.0](https://img.shields.io/github/license/camilbenameur/gatehaul)](LICENSE)
[![Claude Code plugin](https://img.shields.io/badge/Claude%20Code-plugin-d97757)](#install-the-claude-code-plugin)

**A Claude Code skill that runs your builds and tests in your own GitHub Codespaces, and proves they actually ran.**

Coding agents run builds and test suites hundreds of times a day. On a laptop this is slow and noisy. Remote, three things go wrong: an agent cannot block for 20 minutes on a test run, a "green" that ran zero tests or tested a stale commit slips through, and the sandbox that runs agent-written code should not hold your credentials.

gatehaul is two things in one repository:

- **A Claude Code plugin with a `gatehaul` skill.** Claude learns when to send work to a codespace, how to wait for it without blocking, what each exit code means, and the rules that keep it safe (never resubmit a job whose answer was lost, never trust job output, ask before creating a codespace).
- **The `gatehaul` CLI it drives**: a single Go binary on top of [`gh`](https://cli.github.com/), with zero configuration. It works on its own too, from any agent or a terminal.

> **Status: early development.** `doctor`, `up`, `down`, `run`, `wait`, `log`, `status`, `cancel`, `gen`, `apply` and `gate` work today. Scheduling over several codespaces, the `Stop` hook and test counting for `npm` and `cargo` are next. The technical specification is [docs/SPEC.md](docs/SPEC.md).

## Install the Claude Code plugin

In Claude Code:

```text
/plugin marketplace add camilbenameur/gatehaul
/plugin install gatehaul@gatehaul
```

(On Claude Code 2.1.275 or later, one step: `/plugin install gatehaul --marketplace camilbenameur/gatehaul`.)

Then ask Claude to "run the tests in a codespace". The first time, or when the installed CLI is older than the skill needs, the skill installs the CLI from the latest release, after checking it against the release's `SHA256SUMS` and, when your `gh` can verify it, its build provenance, and runs `gatehaul doctor`. You need `gh` 2.81 or later, logged in with the `codespace` scope:

```bash
gh auth refresh -h github.com -s codespace
```

Without the plugin system, copy [`skills/gatehaul`](skills/gatehaul) into `~/.claude/skills/` (all your projects) or `.claude/skills/` (one project).

## How it works

```mermaid
flowchart LR
    subgraph Laptop["Your laptop"]
        Agent["Coding agent"]
        WT["Git working tree"]
        CLI["gatehaul CLI"]
        Cache[("Job cache")]
        San{{"Patch sanitiser"}}
    end
    GH["gh CLI: holds your GitHub token"]
    subgraph CS["Your codespace gatehaul-1"]
        Runner["runner.sh: installed on first call"]
        Queue[["Queue and lock"]]
        Job["Detached job: no tokens, own session"]
        Repo[("Bare repo and worktrees")]
    end
    Agent -->|"run, gen, wait, log"| CLI
    WT -->|"commit HEAD"| CLI
    CLI <-->|"job ids, states"| Cache
    CLI -->|"gh codespace ssh: bash -s"| GH
    GH --> Runner
    Runner -->|"incremental git bundle"| Repo
    Runner --> Queue --> Job
    Repo -->|"checkout of the exact sha"| Job
    Job -->|"exit code, log, patch"| Runner
    Runner -->|"status and log tail"| CLI
    CLI -->|"patch of a gen job"| San
    San -->|"checked, then applied"| WT
```

- **Commits in.** `run` sends the commit of `HEAD` as an incremental `git bundle`, never your uncommitted files: `run` warns about modified tracked files (not tested until committed) and, more softly, about untracked files (not in git, so not sent). The job checks out that exact sha and verifies it before running.
- **Jobs outlive the agent.** The job is detached on the codespace. `run` waits at most `--block` (5 minutes), then hands back a job id; `wait` and `log` pick it up later, even after the laptop slept. The limit is the codespace's idle timeout, 30 minutes on one that `up` created: with no connection for that long, GitHub stops the codespace and a job still running ends `lost`. An open `gatehaul wait` counts as a connection, so keep one going for a longer job. The codespace keeps a finished job for 7 days: a later `run` or `gen` then removes it, with its log and a patch that was never fetched. A lost answer is never resubmitted blindly: the submit is idempotent and `wait <id>` finds the one job.
- **Patches out.** `gen` runs a command that changes files (`gofmt -w .`, a code generator) and brings the change back as a patch. The patch is hostile input, so it is checked on a tree diff before anything is written, and applied once.
- **No setup on the codespace.** Every call carries the runner script; a codespace with an SSH server (GitHub's default image has one), `bash`, `git`, coreutils and util-linux is enough. One SSH round trip per call, about 5 s.
- **Fit for agents.** Every command has `--json`; every error has a stable code and a `Fix:` line with the command that fixes it; exit codes mean one thing each.

## Life of a job

```mermaid
sequenceDiagram
    autonumber
    participant A as Agent
    participant G as gatehaul
    participant C as Codespace
    A->>G: gatehaul gen -- gofmt -w .
    G->>C: probe: install runner, known commits
    G->>C: submit: job id, bundle, command
    C-->>G: accepted, then the session closes
    Note over C: the job runs detached,<br/>the patch is computed<br/>against the sent sha
    G->>C: wait, in slices of up to 60 s
    C-->>G: succeeded, log tail, patch sha256
    G->>C: patch
    C-->>G: patch bytes
    Note over G: sha256 check, tree-diff checks,<br/>lock, preimage backup
    G-->>A: job=1-01J... state=succeeded exit=0<br/>patch: applied 3 files
```

If the laptop disconnects at any step, `gatehaul wait <id>` resumes from where it stopped. If the codespace restarts mid-job, the job ends `lost`, never silently green.

## Use the CLI directly

The skill installs it for you. To install it by hand, run [`skills/gatehaul/scripts/install.sh`](skills/gatehaul/scripts/install.sh) (it needs `gh`, verifies `SHA256SUMS` and, when your `gh` can, the build provenance, and refuses a file that does not match), download a binary from the [releases](https://github.com/camilbenameur/gatehaul/releases), or build from source with Go 1.26 or later: `go install github.com/camilbenameur/gatehaul/cmd/gatehaul@latest`.

```bash
cd your-repo
gatehaul doctor                  # checks gh, auth, the codespace scope, git, the repo and the hosts; prints a fix for each problem
gatehaul up                      # creates gatehaul-1 (asks first: it uses your Codespaces quota)
gatehaul run -- go test ./...    # sends HEAD, runs it, returns a job id after 5 minutes if it is still running
gatehaul run --cd src/api -- go test ./...   # same, in a subdirectory of the repository (relative to its root)
gatehaul wait                    # waits for the pending job of HEAD; never cancels it
gatehaul log --tail 50           # the end of its log
gatehaul status                  # what runs and what waits on each host (never wakes one)
gatehaul cancel                  # stops the pending job of HEAD (or: cancel <id>); safe to repeat
gatehaul gen -- gofmt -w .       # runs, then applies the patch of the files it changed
gatehaul gate                    # runs the detected Go or pytest gate; exit 4 if the tests cannot be proven to have run
                                 # or, instead, your own command, which prints go test -json events or writes a JUnit report:
                                 #   gatehaul gate -- go test -json ./pkg/...
                                 # the first gate of a directory is remembered: another one is refused until you pass --accept-drop
gatehaul down                    # stops the codespaces that run nothing
```

## Features

| | Feature | State |
|---|---|---|
| ✅ | Zero configuration: repository, account, hosts and machine type are inferred from `gh` and git | done |
| ✅ | `up` / `down` with explicit idle timeout, retention and a cap of 2 codespaces; never creates one without asking | done |
| ✅ | Asynchronous jobs: `run`, `wait`, `log`, with byte cursors and capped output for the agent's context | done |
| ✅ | Idempotent submit, `outcome_unknown` instead of a double job, reconciliation of lost jobs after a restart | done |
| ✅ | Process control: TERM, then KILL, then a sweep of everything the job started, even what escaped its session | done |
| ✅ | `gen` and `apply`: patches checked on a tree diff (symlinks, `.git`, `..`, Windows 8.3 names, case collisions, LFS, size bombs), sensitive paths refused or listed, transactional apply | done |
| ✅ | `gate`: proof of execution, computed on your machine from the log. Zero tests executed, fewer tests than the ratchet (which only goes down with `--accept-drop`), a changed gate command or a tree left dirty is a false green and exits 4. Counts `go test -json` and JUnit XML (pytest) | done |
| 🔜 | Test counting for `npm test` and `cargo test`, and a `gatehaul.toml` for stages and thresholds | next |
| ✅ | Read-only `status` and `queue`: each host's running job and queue, or one job's state, without waking a stopped codespace | done |
| ✅ | `cancel` stops a queued or running job and everything it started; safe to repeat. `wait --any` returns when the first of several jobs ends | done |
| 🔜 | Several codespaces behind one queue, with priorities | next |
| 🔜 | A Claude Code `Stop` hook that refuses to end a turn without a green gate on `HEAD` | next |
| ✅ | Claude Code plugin and skill, with an installer that verifies the checksum and, when your `gh` can, the build provenance | done |
| ✅ | Pre-release binaries for Linux, macOS and Windows, with `SHA256SUMS` | done |
| ✅ | Signed releases, since v0.1.0-alpha.5: `SHA256SUMS` signed with cosign (keyless), SBOMs and build provenance attestations | done |

Exit codes: `0` ok, `1` the command failed, `2` usage, `3` still running, `4` false green, `5` environment, `6` patch refused.

## Security

[docs/threat-model.md](docs/threat-model.md) lists what gatehaul protects, against whom (the code of the job and the content of the repository) and what it does not claim. Logs and patches that come back from a codespace are untrusted data. To report a vulnerability, see [SECURITY.md](SECURITY.md).

## Limits

- **Trusted projects only.** The job environment has no GitHub token and git's credential helper is disabled, but a codespace also keeps tokens in files under `/workspaces/.codespaces/shared/` that code running there can read.
- **Your own account and repositories**, within your Codespaces quota. gatehaul is not a shared build farm, and it stays within two codespaces unless you raise the cap.

## License

[Apache-2.0](LICENSE)
