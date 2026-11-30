# Feature 009 Feasibility

**Status**: Blocked

## Baseline and Probe Plan

2026-11-30, planning baseline `eeca428`. The active branch contains the predecessor send feature (`git merge-base --is-ancestor 90f77df HEAD`, exit 0). Go reports `go1.27.4 windows/amd64`. `go mod verify` passed, and the whatsmeow replacement remains `bedcf0185245`. Existing CI targets native Windows, Linux and macOS; its standard package sweep does not run the feature's `testdata` packages. T002–T004 use local synthetic transport, private temporary paths and temporary SQLite. T005 specifies the explicit native matrix commands.

## Media Discovery Cancellation

| Date | Command (`CGO_ENABLED=0`) | Result |
| --- | --- | --- |
| 2026-11-30 | `go test -count=1 -timeout 30s -v ./specs/009-media-download-cache/testdata/feasibility/network` | Exit 1, one failure on native Windows/amd64. |
| 2026-11-30 | `go test -count=3 -timeout 30s ./specs/009-media-download-cache/testdata/feasibility/network` | Exit 1, same failure in all three runs. |
| 2026-11-30 | `go vet ./specs/009-media-download-cache/testdata/feasibility/network` | Exit 0. |
| 2026-11-30 | `go test -count=1 -timeout 110s -v ./specs/009-media-download-cache/testdata/feasibility/network` | Exit 1 on native Windows/amd64: the deadline case failed as expected; the timeout and Disconnect cases passed (2 of 3 tests). |
| 2026-11-30 | `go vet ./specs/009-media-download-cache/testdata/feasibility/network` | Exit 0 with the expanded probe. |

The [probe](testdata/feasibility/network/network_test.go) holds a media-discovery reply in `internal/wasim` while a second download on the same pinned client waits. The second call's 100 ms deadline expires, but it has not returned at the 500 ms observation point. It drains after the holder is canceled. The pinned `refreshMediaConn` takes `mediaConnLock` with `sync.Mutex.Lock` before the context-aware query. The feature's cache slot serializes download calls, not other client operations that share media discovery, including upload and history download.

With an uncanceled holder, both calls drained at 75.001 s from waiter start, when the holder got the library's default IQ timeout. In the separate Disconnect case, both calls drained 5 s after Disconnect began, consistent with the pinned IQ retry's reconnect wait. These are single-holder observations, not a queue-wide upper bound. This reproduces a breach of the feature's 60 s work and 65 s guard budgets; it does not demonstrate a shutdown-order violation or prove production quiet stop. Disconnect clears pending replies, and shutdown must retain ownership until actual return. The loopback probe rejects all media HTTP requests and does not exercise the proposed attachment adapter or a real account.

Application-only admission cannot guard the lock: library-started app-state blob downloads call `cli.Download` and reach media discovery without an application gate. The preferred fix is context-aware lock acquisition in the fork. It requires an explicit owner decision before changing the pin, followed by the fork acceptance gates and quiet-stop pass-rate run. The alternative is an owner-approved revised work budget: return a deadline error on time, forbid late publication, and keep the slot, lease and accounting until actual return. That alternative needs a reviewable bound covering contenders and the Disconnect path; a single 75 s observation does not establish one. Neither option has been approved or implemented.
