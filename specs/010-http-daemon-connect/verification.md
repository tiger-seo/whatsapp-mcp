# Feature 010 Verification: HTTP Daemon and Shared Session

Evidence for feature 010. Commands, dates, commits, counts and exit codes read from the commands themselves. A step
that was not run is "not verified".

## Owner reviews

| Stage | Date | Commit | Verdict | Owner decision |
| --- | --- | --- | --- | --- |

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

## Not verified

- Native Linux and macOS runs of F1-F5 (need an owner-approved temporary CI job).
- Everything after the design review: no production code exists yet.
