// Package gate is the proof of execution behind "gatehaul gate".
//
// A gate runs a test command on a host and then decides, on the laptop and
// from the log it fetched, whether the tests really ran. The package holds the
// parts that do not need a host:
//
//   - the parsers that count executed, passed, failed and skipped tests from
//     "go test -json" events and from JUnit XML (ParseGoTestJSON, ParseJUnit);
//   - the verdict rules (Evaluate), a pure function of the counts, the ratchet
//     and what the job recorded;
//   - the wrapper that makes a command write its JUnit report where the
//     controller can read it back (Wrap, Pattern, Extract);
//   - the ratchet, a count that only goes down with human approval, stored as
//     a git ref in the local repository (Ratchet), and the approval of the
//     gate policy on first use (Policies).
//
// What the log says is data from the host: a test suite that prints forged
// events can fake a count. The gate protects against the false green of a
// command that ran no test, ran fewer than before, or dirtied the tree. It is
// not a defence against a test suite written to cheat (docs/SPEC.md §3).
package gate
