# Feature 010 Verification: HTTP Daemon and Shared Session

Evidence for feature 010. Commands, dates, commits, counts and exit codes read from the commands themselves. A step
that was not run is "not verified".

## Owner reviews

| Stage | Date | Commit | Verdict | Owner decision |
| --- | --- | --- | --- | --- |
| design | 2026-12-17 | 961c989 | BLOCK | |

## Feasibility

Probes F1-F5 and their results are in [feasibility.md](feasibility.md). Summary on 2026-12-17:

| Gate | Windows (native) | WSL2 | Linux native | macOS native |
| --- | --- | --- | --- | --- |
| F1 router | pass | pass | not verified | not verified |
| F2 admission | pass | pass | not verified | not verified |
| F3 stop | pass | pass | not verified | not verified |
| F4 relay | pass | pass | not verified | not verified |
| F5 latch | pass | pass | not verified | not verified |

F5 result for the owner's decision at the design review: none of 47 authenticated inputs fired the SDK error latch;
without the guard a duplicate `notifications/initialized` does (positive control). See
[research R7](research.md#r7-residual-risks-to-record).

## Open owner decisions

Raised by the design review of 2026-12-17 (round 1); none is decided yet.

1. Native Linux and macOS runs: approve the temporary CI job (`.github/workflows` job on the feature branch, removed
   afterwards, as in feature 009), or accept the gap in writing in `feasibility.md`.
2. Diagnostics flood: a burst of guard denials or tool errors from authenticated clients can fill the 16-record
   mandatory diagnostics queue and stop the daemon for every session (backlog 008). Accept this and say so in
   FR-009 (done as a noted exception), or count repeated refusals instead of queuing one record each.
3. Port squatting and port 8000 (FastMCP's default): accept, or ask for a mitigation.
4. Not verified with real clients: whether n8n's MCP client sends `DELETE` on close and its request timeout (about 60
   s?), and whether Electron-based clients send `Origin`.

## Not verified

- Native Linux and macOS runs of F1-F5 (need an owner-approved temporary CI job).
- Everything after the design review: no production code exists yet.
