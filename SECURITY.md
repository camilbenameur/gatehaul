# Security policy

gatehaul runs commands in codespaces on behalf of a coding agent and writes
patches into a working tree. A flaw in it matters. This page says how to
report one and what counts as one. What gatehaul protects, against whom, and
what it does not claim is written in the [threat model](docs/threat-model.md).
gatehaul has not been audited by a third party.

## Reporting a vulnerability

Use the private vulnerability reporting of this repository: open the
**Security** tab and choose **Report a vulnerability**. The report is visible
only to the maintainers and to you.

If the button is not there, open a public issue that says only "I have a
security report and need a private way to send it", with no detail, no
version and no code. A maintainer answers with a private channel.

Do not open a public issue, a discussion or a pull request for a
vulnerability.

A useful report has the version (`gatehaul version`), the operating system,
what you did, what happened, and what the documents say should have happened.

You get a first answer within 14 days. There is no bounty. You are credited
in the release notes unless you ask not to be.

## Supported versions

Fixes are made on the latest release (pre-releases included) and on `main`.
Older releases get no fix: upgrade.

## What is a vulnerability

- a patch that `gen` or `apply` accepts and that writes outside the reviewed
  change set (a symlink, `.git`, `..`, a Windows alias, a case collision);
- a way for job output to make gatehaul or its skill run a command, apply a
  patch or change a verdict;
- a false green that the gate documents as impossible;
- a token leaking into a job's environment, a log or a patch;
- a release asset that does not verify against its signature or attestation.

Documented limits are not vulnerabilities: code running in a codespace can
read the tokens the codespace keeps in its files (see the threat model).

## Verifying a release

```bash
gh attestation verify gatehaul_<tag>_<os>_<arch> --repo camilbenameur/gatehaul \
  --signer-workflow camilbenameur/gatehaul/.github/workflows/release.yml \
  --source-ref refs/tags/<tag>
```

The installer ([`skills/gatehaul/scripts/install.sh`](skills/gatehaul/scripts/install.sh))
does this when `gh` supports it, refuses a file that does not verify, and
always checks `SHA256SUMS`. The releases before v0.1.0-alpha.5 have no
attestation: the installer takes one only when it is asked for by name. The
checksum file is also signed with cosign (keyless): `SHA256SUMS.sigstore.json`.
