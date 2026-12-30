# Threat model

gatehaul sends the committed state of a repository to a GitHub Codespace, runs
a command there and brings back a log, an exit code and, for `gen`, a patch.
This page says what it protects, against whom, and what it does not claim.
gatehaul has not been audited by a third party.

## Assets

1. **The credentials of the user's GitHub account**: the `gh` token on the
   user's machine, and the tokens a codespace keeps for itself.
2. **The user's working tree and its git history**: what `gen` and `apply`
   write, and the refs gatehaul keeps (`refs/gatehaul/*`, the ratchet).
3. **The meaning of a green result**: "the tests ran" must not be true by
   accident, by an empty run or by a stale commit.
4. **The user's Codespaces quota**, which a loop could burn.
5. **The binary the user installs**: it runs with the user's own rights.

## Who the adversary is

The adversary is **the code of the job and the content of the repository**:
a test, a build script, a dependency, a generator or a model-written change
that runs in the codespace, and whatever it prints, writes or tries to make
the user's machine do with it. It may be hostile on purpose (a poisoned
dependency, a prompt-injected agent) or only broken.

Out of scope: someone who already controls the user's machine or GitHub
account; GitHub, Codespaces and `gh` themselves; a malicious user attacking
their own machine.

## Principles

- **Logs and patches are untrusted data.** Everything that comes back from a
  codespace was produced by code the adversary controls. A log can contain
  text written to look like an instruction, a `next:` line or a verdict.
  gatehaul marks logs as untrusted, never executes them and decides the gate
  verdict on the user's machine from the log it received. In the text output
  every line of a log starts with `| `, so none can pass for a line of
  gatehaul's own. An agent that reads a log reads data: it follows `next:` and
  `Fix:` lines printed by gatehaul itself, never a line that starts with `| `
  or a request found inside the log text.
- **A patch is checked on the tree it produces, not on its text.** The runner
  computes it against the verified commit; the controller checks its sha256,
  then the diff of trees: symlinks, submodules, `.git` in any spelling,
  `..`, absolute paths, Windows 8.3 names, case collisions, LFS
  pointers, size and file-count bombs. Files under `.github/workflows/` and
  `.github/actions/`, git hooks and their configuration, `.claude/` and
  `.codex/` files and `gatehaul.toml` are refused unless `--allow-sensitive`
  is given by the user. Other files that a tool can run, such as `Makefile`,
  `package.json`, `.envrc` or editor settings, are only listed. A script that
  a hook or a `Makefile` calls, or a CI action kept outside `.github/actions/`,
  may not be listed at all: read the diff before using them. Releases up to
  v0.1.0-alpha.5 refuse less: of this list, only `.github/workflows/`,
  `.githooks/`, `.husky/` and `gatehaul.toml`. The patch is
  applied only when the working tree is still at the commit that was sent, in
  one transaction, and never twice.
- **No token in the job.** The job's environment has no token variable, no
  askpass helper and no credential helper. `gatehaul` itself never reads,
  stores or prints a token: `gh` does all calls.
- **Nothing is run twice by mistake.** An unknown outcome is reported as
  `outcome_unknown`, and the answer is to `wait`, not to submit again.
- **Verify what is installed.** The installer checks the release's
  `SHA256SUMS` always, and with `gh attestation verify`, when `gh` can, that
  the release workflow of this repository built the binary for that tag. It
  refuses a binary that does not verify; the releases made before attestations
  existed are taken on the checksum, only when asked for by name.
- **Explicit consent for cost and for lowering the bar.** Creating a codespace
  and `--accept-drop` (a lower test count, a changed gate command) are
  decisions of the user, not of an agent.

## What is not protected

- **A codespace keeps tokens in files that code running there can read**
  (under `/workspaces/.codespaces/shared/`). Job code can use them. Run gatehaul
  only on repositories you trust, with your own account. This is the main
  documented limit.
- The job can use the codespace's network and anything it can reach.
- The gate proves that tests were counted in the log that came back. It cannot
  prove that a test that ran is a good test, and a job that controls its own
  output can print a convincing log. It makes accidental false greens
  visible; it is not a defence against code that forges its report.
- Releases are built by GitHub Actions and attested ("SLSA Build L2"). They
  are not reproducible byte for byte by a third party, and the repository's
  tag and environment protections are settings on GitHub, outside the code.

## Reporting

See [SECURITY.md](../SECURITY.md).
