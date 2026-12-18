# Feature 010 Verification: HTTP Daemon and Shared Session

Evidence for feature 010. Commands, dates, commits, counts and exit codes read from the commands themselves. A step
that was not run is "not verified".

## Owner reviews

| Stage | Date | Commit | Verdict | Owner decision |
| --- | --- | --- | --- | --- |
| design | 2026-12-17 | 961c989 | BLOCK | |
| design | 2026-12-17 | 2a26024 | BLOCK | |
| design | 2026-12-18 | 5d070d9 | BLOCK | |
| design | 2026-12-18 | f611d82 | CONCERNS | Accept decisions 2, 3, 5, 6 and 7; fix the low finding (2026-12-18) |
| design | 2026-12-18 | f0c3101 | CONCERNS | Fix finding 8, restate the revisit points, approve the budget values (2026-12-18) |
| design | 2026-12-18 | 6fbac4d | CONCERNS | Accept that a token holder can also fill the connection slots (2026-12-18) |
| design | 2026-12-18 | c76c950 | PASS | |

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

## Owner decisions

Raised by the design reviews of 2026-12-17 and 2026-12-18. The owner (`tiger-seo`) decided on 2026-12-18; recorded in
`docs/specification.md` §8.11. The accepted items are residual risks with every application bound enforced; no expiry
date was set.

| # | Question | Decision |
| --- | --- | --- |
| 1 | Native Linux and macOS runs | Temporary CI job approved; done. |
| 2 | A burst of guard denials or tool errors from authenticated clients fills the 16-record diagnostics queue and stops the daemon for every session | Accepted; revisit before the next tagged release that includes `serve` ([backlog](../../docs/backlog/008-rapid-send-diagnostic-overflow.md)). |
| 3 | Another process on the port, port 8000 included, receives the token from `--connect` | Accepted; the operator guide says so. |
| 4 | n8n's `DELETE` on close, its request timeout, re-initialization after a `404`, and `Origin` from Electron clients | Not verified; needs real clients. |
| 5 | Embedded `stdio` stops offering the 2026-07-28 protocol (FR-017, R9); only the go-sdk client's fallback was checked | Accepted. |
| 6 | The other residual risks of [research R7](research.md#r7-residual-risks-to-record), among them a session whose `initialize` was refused over HTTP holding one of 8 slots until the idle close | Accepted. |
| 7 | A local process without the token takes all the connection slots (16 when accepted, 128 since row 8); new connections are closed and `--connect` relays exit | Accepted; the alternative is in the [backlog](../../docs/backlog/010-connection-exhaustion.md), to revisit before the next tagged release that includes `serve`. |
| 8 | Round 5: clients that hold the token can fill the 16 slots too (idle keep-alive connections of several `--connect` relays), and a relay then exits 1; decision 7 does not cover this | Fix: 128 connections, and at most 10 (2 idle) per relay. A direct HTTP client with the token is not held to that cap. |
| 9 | Round 6: a direct HTTP client with the token can fill all 128 connections, and a quiet relay then exits 1; decision 7 named only a process without the token | Accepted; revisit with decision 7. |

Round 5 also asked for a release as the revisit point of decisions 2 and 7 (`v0.2.0` already offers sending), done
above, and for an approval of the values: the owner approved the plan's budget table, with 128 connections, on
2026-12-18.

## Not verified

- F1-F5 on linux/arm64 and darwin/amd64.
- Everything after the design review: no production code exists yet.
