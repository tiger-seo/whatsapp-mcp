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

The original probe at `64a37b9` holds a media-discovery reply in `internal/wasim` while a second download on the same pinned client waits. The second call's 100 ms deadline expires, but it has not returned at the 500 ms observation point. It drains after the holder is canceled. The pinned `refreshMediaConn` takes `mediaConnLock` with `sync.Mutex.Lock` before the context-aware query. The feature's cache slot serializes download calls, not other client operations that share media discovery, including upload and history download.

With an uncanceled holder, both calls drained at 75.001 s from waiter start, when the holder got the library's default IQ timeout. In the separate Disconnect case, both calls drained 5 s after Disconnect began. A timed rerun on 2026-11-30 showed that `Disconnect()` itself returned after 5.0007 s and both calls drained immediately afterwards: the delay is Disconnect's bounded wait for the event-handler queue (`client.go:801` in the pin), not the IQ retry's reconnect wait, which ends at once on an expected disconnect. Whether production stops see the same wait was not measured. These are single-holder observations, not a queue-wide upper bound. This reproduces a breach of the feature's 60 s work and 65 s guard budgets; it does not demonstrate a shutdown-order violation or prove production quiet stop. Disconnect clears pending replies, and shutdown must retain ownership until actual return. The loopback probe rejects all media HTTP requests and does not exercise the proposed attachment adapter or a real account.

Application-only admission cannot guard the lock: library-started app-state blob downloads call `cli.Download` and reach media discovery without an application gate. The preferred fix is context-aware lock acquisition in the fork. It requires an explicit owner decision before changing the pin, followed by the fork acceptance gates and quiet-stop pass-rate run. The alternative is an owner-approved revised work budget: return a deadline error on time, forbid late publication, and keep the slot, lease and accounting until actual return. That alternative needs a reviewable bound covering contenders and the Disconnect path; a single 75 s observation does not establish one.

The [revised probe](testdata/feasibility/network/network_test.go) asserts that a waiter with a 100 ms deadline and an already-canceled waiter both return their own context error while the holder is still active. The Disconnect case requires the waiter to return **before** disconnecting and then checks that the holder exits. These tests no longer assert the old blocking behavior.

| Date | Command (`CGO_ENABLED=0`, Windows/amd64) | Result |
| --- | --- | --- |
| 2026-11-30 | `GOWORK=off go test -count=1 -timeout 30s -v ./specs/009-media-download-cache/testdata/feasibility/network` | Exit 1 on the unchanged pin; all three cases failed to return within the 1 s observation window while the holder was active. |
| 2026-11-30 | With a temporary `GOWORK` replacing `go.mau.fi/whatsmeow` with the local `media-conn-context-lock` branch in `D:\projects-mou\whatsmeow` (uncommitted at the time; later committed as `dc20f32`), `go test -count=3 -timeout 60s -v github.com/tiger-seo/whatsapp-mcp/specs/009-media-download-cache/testdata/feasibility/network` | Exit 0; all nine checks passed. Deadline waiters returned in 100–101 ms, already-canceled waiters returned in under 1 ms, and the holder exited after Disconnect. |
| 2026-11-30 | With the same local override, `go vet github.com/tiger-seo/whatsapp-mcp/specs/009-media-download-cache/testdata/feasibility/network` | Exit 0. |

This verifies the cancellation behavior of the local, uncommitted fork fix only. The current pin still reproduces the blocker. No pin changed; the exact candidate revision and the remaining acceptance gates are not verified here.

## Pin Move to `dc20f32`

By owner decision, `go.mod` now replaces whatsmeow with `github.com/tiger-seo/whatsmeow v0.0.0-20261130225948-dc20f32f0d24`: the fork's `whatsapp-mcp` branch, which is `receive-bounds` (`bedcf01`) plus one commit that makes waiting for the media connection lock end with the caller's context. `go.sum` changed only in the fork's two lines; the fork's `go.mod` hash is unchanged. The downloaded module matched the fork commit in all 267 files. `TestQuietAllowListPin` now expects `-dc20f32f0d24`; the quiet allow-list is empty, so no entry needed review. The app-state stop test matches the app-state lock, not the media lock.

The added commit is outside the Fork Acceptance Contract's gated items, like the waiter cleanup listed there. It changes no acknowledgement, retry, history, reconnect or shutdown behaviour, so contract item 7 still holds. The same change, with a self-contained test, is on the fork's `media-conn-context-lock` branch based on upstream `main` (`bc7a067`) for an upstream pull request.

| Date (UTC) | Command (`CGO_ENABLED=0` unless stated) | Result |
| --- | --- | --- |
| 2026-11-30 | In the fork: `go test -count=1 -run TestRefreshMediaConn -v .`, then the same on the parent without the fix | Exit 0 with the fix (waiter returns at its 50 ms deadline). Without it: exit 1, the waiter blocked 75.001 s and a cancelled caller took the lock. |
| 2026-11-30 | In the fork: `go test -count=1 ./...`; `go test -count=50 -run TestRefreshMediaConn .`; `gofmt -l .`; `go vet .` | Exit 0 for each; gofmt printed nothing. |
| 2026-11-30 | `gofmt -l .`; `go vet ./...`; `go mod verify`; `go build ./cmd/whatsapp-mcp`; the five CI target builds | gofmt printed nothing; every command exit 0. |
| 2026-11-30 | `go vet`, `go test -count=1` and `go build` of `./internal/wa/testdata/cmd/session-check` | Exit 0 for each. |
| 2026-11-30 | `go run golang.org/x/vuln/cmd/govulncheck@v1.9.0 ./...` | Exit 0, no vulnerabilities found. |
| 2026-11-30 | `go test -count=1 -v github.com/tiger-seo/whatsapp-mcp/specs/009-media-download-cache/testdata/feasibility/network`, no workspace override | Exit 0, three cases. Deadline waiters returned in 100–101 ms and the already-canceled waiter at once, all while the holder was active. |
| 2026-11-30 | `go test ./... -count=1 -timeout 30m` | Exit 1: `TestMCPMessageAcceptanceScale` (`sparse_needle`, `not-present`) hit its 5 s store deadline while builds, govulncheck and the probe ran at the same time. Every other package passed. |
| 2026-11-30 | `go test -count=1 -timeout 15m -v -run '^TestMCPMessageAcceptanceScale$' ./internal/mcp`, alone | Exit 0; requests took 2.56 s and 2.30 s. |
| 2026-11-30 | `go test -count=1 -timeout 30m ./internal/mcp`, alone | Exit 0 (200 s). |
| 2026-11-30 | `WA_MEASURE=1 go test -count=1 -timeout 60m -v -run '^TestQuietStopPassRate$' ./internal/wa` | Exit 0; 50 of 50 stops passed for each of `pair`, `stdio` and `serve`. |
| 2026-11-30 | WSL2, Go 1.27.4, `CGO_ENABLED=1 go test -race -p 1 -count=1 -timeout 40m ./internal/wa ./cmd/whatsapp-mcp go.mau.fi/whatsmeow` | Exit 0 for all three packages. Recorded as WSL2, not native Linux. |

This clears the media-discovery cancellation blocker for the pin on Windows/amd64, with the race run in WSL2. It does not change the feature's status: the other feasibility controls, native Linux and macOS runs, and the owner design review remain open.

## Independent Storage and Quota Probes

| Date | Command (`CGO_ENABLED=0`) | Result |
| --- | --- | --- |
| 2026-11-30 | `go test -count=1 -v ./specs/009-media-download-cache/testdata/feasibility/private` | Exit 0, two tests on Windows/amd64 and NTFS. |
| 2026-11-30 | `go test -v -count=1 ./specs/009-media-download-cache/testdata/feasibility/cache` | Exit 0, six tests and 13 subtests on Windows/amd64. |
| 2026-11-30 | `go test -v -count=1 ./internal/store -run 'TestWALStaysWithinItsLimit\|TestDisk'` | Exit 0, five existing store tests. |
| 2026-11-30 | `go vet ./specs/009-media-download-cache/testdata/feasibility/private ./specs/009-media-download-cache/testdata/feasibility/cache` | Exit 0; private-package vet also passed targeting Linux/amd64 and macOS/arm64, without a native run. |

The NTFS probe demonstrates exclusive creation, no-replace rename without changing a conflicting file, preservation of file identity and a flushed named-stream marker across rename, and removal through the opened handle. It does not prove crash durability, all adversarial substitutions or filesystem allocation bounds. Native Linux and macOS runtime evidence is outstanding.

The SQLite prototype demonstrates transactional quota boundaries, reopening pending and replacement charges, interrupted transaction rollback and absence-only reconciliation. Allocation, time and disk-headroom limits in this prototype are modeled. Native peak allocation, crash-boundary recovery, sustained maintenance contention, and integration with the existing store's guards remain unverified. The separate store tests do not establish that integration. Neither T003 nor T004 is complete.
