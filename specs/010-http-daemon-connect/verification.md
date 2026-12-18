# Feature 010 Verification: HTTP Daemon and Shared Session

Evidence for feature 010. Commands, dates, commits, counts and exit codes read from the commands themselves. A step
that was not run is "not verified".

## Owner reviews

| Stage | Date | Commit | Verdict | Owner decision |
| --- | --- | --- | --- | --- |
| design | 2026-12-17 | 961c989 | BLOCK | |
| design | 2026-12-17 | 2a26024 | BLOCK | |
| design | 2026-12-18 | 5d070d9 | BLOCK | |
| design | 2026-12-18 | f611d82 | CONCERNS | |

## Feasibility

Probes F1-F5 and their results are in [feasibility.md](feasibility.md). Summary on 2026-12-17:

| Gate | Windows (native) | WSL2 | Linux native (amd64) | macOS native (arm64) |
| --- | --- | --- | --- | --- |
| F1 router | pass | pass | pass | pass |
| F2 admission | pass | pass | pass | pass |
| F3 stop | pass | pass | pass | pass |
| F4 relay | pass | pass | pass | pass |
| F5 latch | pass | pass | pass | pass |

Linux and macOS: 2026-12-18, commit `ea46ac9`, CI run 50264580508 (temporary job approved by the owner, since removed), 7 of
7 commands exit 0 and 46 passing tests and subtests on each; commands in [feasibility.md](feasibility.md#t007-native-runs).

The full `ci` run of the same push (50264580387) failed in two places that this branch does not change: `govulncheck`
(Go 1.27.4 standard library, fixed in 1.27.5; also in run 49003735492 on 2026-12-12) and
`TestMCPStdioOfflineRead/info` on Linux ([backlog](../../docs/backlog/008-stdio-offline-read-busy.md)).

F5 result for the owner's decision at the design review: none of 47 single authenticated inputs on the HTTP path
fired the SDK error latch, but two other things do with today's guard: a `tools/list` or `tools/call` after an
`initialize` the guard refused (HTTP and `stdio`), and per-request protocol metadata on `ping`, `initialize` or
`logging/setLevel` (`stdio` only). Without the guard a duplicate `notifications/initialized` does too (positive
control). The design answers both with [research R9](research.md#r9-one-protocol-handshake-on-every-transport),
not yet implemented (T037). See [research R7](research.md#r7-residual-risks-to-record).

## Open owner decisions

Raised by the design reviews of 2026-12-17 and 2026-12-18 (rounds 1 to 3); decision 1 is done, the others are open.

1. Native Linux and macOS runs: the owner approved the temporary CI job on 2026-12-18; done.
2. Diagnostics flood: a burst of guard denials or tool errors from authenticated clients can fill the 16-record
   mandatory diagnostics queue and stop the daemon for every session (backlog 008). Accept this and say so in
   FR-009 (done as a noted exception), or count repeated refusals instead of queuing one record each.
3. Port squatting and port 8000 (FastMCP's default): accept, or ask for a mitigation.
4. Not verified with real clients: whether n8n's MCP client sends `DELETE` on close and its request timeout (about 60
   s?), whether n8n initializes again after a `404` for an idle session, and whether Electron-based clients send
   `Origin`.
5. Embedded `stdio` stops offering the 2026-07-28 protocol (FR-017, R9): a client that tries it falls back to
   2025-11-25. Only the go-sdk client's fallback was checked, not other SDKs'.
6. The other residual risks of [research R7](research.md#r7-residual-risks-to-record), among them that a session
   whose `initialize` was refused over HTTP holds one of the 8 slots until the 10 minute idle close.
7. Connection exhaustion (round 4, medium): a local process without the token can keep all 16 connections open; new
   connections are then closed at accept and a `--connect` relay, quiet ones included because of its ping, exits 1.
   Either accept it (research R7, `OPERATIONS.md`, narrower edge-case and SC-005 wording) or change the design (for
   example, drop the oldest unauthenticated connection instead of refusing the new one).

Round 4 also raised one low finding that needs no decision and is not yet answered: a quiet relay can still lose
its session when two pings in a row get `503`, or exit when a ping meets the server's 60 s keep-alive close.

## Not verified

- F1-F5 on linux/arm64 and darwin/amd64.
- Everything after the design review: no production code exists yet.
