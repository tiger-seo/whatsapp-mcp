# Feature 009 Feasibility

**Status**: Verified

The pin move to `dc20f32` cleared the media-discovery blocker, as shown in the pin-move evidence below. `Verified`
covers the controls the [close-out](#gate-close-out) lists as demonstrated; it lists the owner-accepted limits and the
controls moved to implementation tests. Earlier sections record the state at their own time.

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

The NTFS probe demonstrates exclusive creation, no-replace rename without changing a conflicting file, preservation of file identity and a flushed named-stream marker across rename, and removal through the opened handle. The four later checkpoints show process-crash persistence; power-loss durability is not shown. Native Linux and macOS runtime evidence is outstanding.

The SQLite prototype demonstrates transactional quota boundaries, reopening pending and replacement charges, interrupted transaction rollback and absence-only reconciliation. Allocation, time and disk-headroom limits in this prototype are modeled. Native peak allocation, crash-boundary recovery, sustained maintenance contention, and integration with the existing store's guards remain unverified. The separate store tests do not establish that integration. Neither T003 nor T004 is complete.

## Windows Process Crash and Allocation Gate

Base revision `7e2a881` plus the two uncommitted probe files linked below. Host: Windows 10/amd64, Go 1.27.4.
Both new runtime probes identified the filesystem of their private temporary fixtures as NTFS. All inputs were synthetic;
no account, CDN, or saved session was used. Linux and Darwin entries below are cross-vet only.

Command notation for the table: `$P` is `./specs/009-media-download-cache/testdata/feasibility`;
`$GO` is `/d/tmp/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.27.4.windows-amd64/bin/go.exe`.
Runs using `$GO` set `CGO_ENABLED=0 GOPROXY=off GOSUMDB=off GOWORK=off GOTOOLCHAIN=local`. Each test and vet
command ran in `sh -c` with `> /d/tmp/kilo/<log> 2>&1; code=$?; echo "exit=$code"; exit "$code"`.

| Date (UTC) | Command | Log | Platform / result |
| --- | --- | --- | --- |
| 2026-12-01 | `CGO_ENABLED=0 GOPROXY=off GOSUMDB=off GOWORK=off go test -count=1 -timeout 30s -v $P/private` | `009-private-test.log` | Windows/amd64; exit 1 before tests. The launcher required checksum DB verification for its toolchain module. Subsequent runs invoked the cached 1.27.4 binary directly, without a module or pin change. |
| 2026-12-01 | `$GO test -count=1 -timeout 30s -v $P/private` | `009-private-native.log` | Windows/amd64, NTFS; exit 0. Initial harness: two killed-child checkpoints (create and marker) plus two baseline tests passed. |
| 2026-12-01 | `$GO test -count=1 -timeout 30s -v $P/private` | `009-private-crash.log` | Windows/amd64, NTFS; exit 1. Create and both baseline tests passed; marker, rename, and remove failed before a valid child checkpoint. The fixture was corrected to use the existing probe's native stream open with shared delete access alongside the open stage handle. |
| 2026-12-01 | `$GO test -count=1 -timeout 30s -v $P/private` | `009-private-crash-rerun.log` | Windows/amd64, NTFS; exit 0. Four of four killed-child checkpoints plus two baseline tests passed (the subprocess entry point is a no-op in the parent suite). |
| 2026-12-01 | `$GO test -count=1 -timeout 30s -v $P/cache` | `009-cache-native.log` | Windows/amd64, NTFS; exit 1. The new allocation probe failed the bound gate; all six existing SQLite/model tests and their 13 subtests passed. |
| 2026-12-01 | `$GO test -count=3 -timeout 30s -v -run ^TestWindowsStreamAllocationCandidate$ $P/cache` | `009-cache-confirm.log` | Windows/amd64, NTFS; exit 1, all three repetitions failed the allocation candidate; all three refused a new fill in the quota prototype. |
| 2026-12-01 | `/d/tmp/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.27.4.windows-amd64/bin/gofmt.exe -l . $P/cache/allocation_windows_test.go $P/private/durability_windows_test.go` | `009-gofmt.log` | Windows/amd64; exit 0, no output. |
| 2026-12-01 | `$GO vet $P/network $P/private $P/cache` | `009-vet-native.log` | Windows/amd64; exit 0 for the three explicit packages. |
| 2026-12-01 | `GOOS=linux GOARCH=amd64 $GO vet $P/private` | `009-vet-linux.log` | Linux/amd64 target, Windows host; exit 0, no native filesystem evidence. |
| 2026-12-01 | `GOOS=darwin GOARCH=arm64 $GO vet $P/private` | `009-vet-darwin.log` | Darwin/arm64 target, Windows host; exit 0, no native filesystem evidence. |

[Process-termination probe](testdata/feasibility/private/durability_windows_test.go): The parent killed four separate
children at acknowledged checkpoints after create, marker write, handle-relative no-replace rename, and exact-handle
removal. Each checkpoint followed a successful `FlushFileBuffers` on the pinned writable directory handle; stage data
and the named stream were flushed separately before the relevant checkpoints. The parent verified the original native
identity and expected contents/marker when present, and checked absence after removal. This demonstrates persistence
through process termination in these fixtures, not loss of kernel caches on power failure, adversarial substitution,
or recovery of a SQLite journal.

[Allocation probe](testdata/feasibility/cache/allocation_windows_test.go): Each run took 1,478 native handle samples
during 32 KiB writes and after flush, truncate, and rename, with a 16 MiB stage, a 15 MiB old file that moved to the
rollback name, and two 32-byte named streams. The three confirmed peaks reported by `FileStandardInfo` were
33,226,816, 33,161,280, and 33,423,424 bytes, respectively: 720,896, 655,360, and 917,504 bytes above the combined
largest logical lengths, including markers. Each marker reported 32 bytes of EOF and 32 bytes of stream allocation;
`FSCTL_GET_RETRIEVAL_POINTERS` on the stage marker returned `ERROR_HANDLE_EOF` and zero bytes of extent data. The stream
data queries do not account for the full native ownership metadata cost or bound transient allocation inside operations.
The sample maxima are observations, not reservations; the stream-only candidate fails the required conservative bound.
The SQLite prototype refused a subsequent fill before stage creation with zero new charges. This does not establish
that no alternative NTFS method can work, or that there is a production admission path. Keep cache writes disabled
where no bound can be shown. The owner must revise or narrow the storage design before proceeding.

| Control | Disposition |
| --- | --- |
| T002 discovery cancellation under contention | Demonstrated on the pin in the prior evidence above; not rerun. |
| T002 encrypted digest/MAC and plaintext digest, HTTPS destination/path/TLS confinement, all attempt/time/byte/header ceilings, no fourth dial, stage reset, zero hosts, incremental live heap | **not verified**; not attempted after the allocation gate failure. |
| T002 retirement during transfer, stop order, quiet stop and history/upload non-regression with the adapter | **not verified**; the earlier quiet-stop pass-rate is baseline evidence only. |
| T003 private pinned root in baseline fixture, exclusive create, no-replace rename, marker and identity, exact-object removal | Demonstrated on Windows/NTFS within the baseline fixture; four native process-crash checkpoints passed. |
| T003 links, junctions/reparse points, hard links, non-regular targets, root substitution, marker mismatch, ACL refusal with unevaluated corrective command, and missing-primitive refusal | **not verified**; not attempted after the allocation gate failure. |
| T004 count/logical/allocation quota boundaries, pending and replacement charges, rollback, and quota recovery with age off | Demonstrated in the transaction model, including absence-only reconciliation; allocation charges are synthetic. |
| T004 conservative native peak bound and refusal without a bound | Bound failed for the tested NTFS candidate. Refusal demonstrated in the prototype only. |
| T004 journal replay at every transition and crash during recovery, startup 10 s/32 MiB actual reads for up to two objects, maintenance with max file and sustained competing calls | **not verified**; not attempted after the allocation gate failure. Model results are not actual budget measurements. |
| T004 existing store 512 MiB headroom and WAL guards, integration with cache, fresh headroom and ENOSPC | Standalone store regressions already recorded above, not rerun. Cache interaction and native cache admission remain **not verified**. |
| T005 native Linux/macOS, or a new WSL2 race run | **not verified** in this run. Native CI is out of scope; no race run was needed for this stopping probe. |

## Windows Second Pass

The earlier allocation failure came from the test design: it had no passing branch, treated an expected resident stream with no extents as a missing bound, and passed a hard-coded `known=false` to the quota model. The measurements above remain historical observations of the unreserved write path, not evidence against a native preallocation strategy.

The second pass used Windows 10/amd64, Go 1.27.4, the same base revision and pin, private synthetic temp fixtures on NTFS, and loopback only. Command notation, offline environment and log capture are as above; `$FMT` is `gofmt.exe` beside `$GO`.

| Date (UTC) | Command | Log(s) | Result |
| --- | --- | --- | --- |
| 2026-12-01 | `$GO test -count=3 -timeout 30s -v -run ^TestWindowsEnforcedAllocation$ $P/cache` | `009-second-allocation.log`, `009-second-allocation-read.log` | NTFS; exit 1 on both runs (3 of 3 refusals each). Zero-access volume handle: `FSCTL_GET_NTFS_VOLUME_DATA` returned `ERROR_INVALID_FUNCTION` (1). Read-access volume open: `ERROR_ACCESS_DENIED` (5). Zero stage files and quota charges in every refusal. |
| 2026-12-01 | `$GO test -count=1 -timeout 2m -v $P/network` | `009-second-network.log`, `009-second-network-bounds.log` | Initial streaming suite exit 0. Expanded run terminated by the shell's 120 s limit; no child exit code captured. |
| 2026-12-01 | `$GO test -count=1 -timeout 20s -v -run ^TestPinnedStreamingHeap$ $P/network` | `009-second-heap.log` | Exit 1; stack showed second fixture waiting for the first fixture's simulator lock. Subtests now close each fixture before starting the next. |
| 2026-12-01 | `$GO test -count=1 -timeout 45s -v $P/network` | `009-second-network-final.log`, `009-second-network-confirm.log` | Exit 0 twice, nine top-level tests each. |
| 2026-12-01 | `$GO test -count=1 -timeout 1m -v $P/private` | `009-second-private.log` | NTFS; exit 0, four process-crash checkpoints, three alias/non-regular cases, ACL and ownership refusal passed. Symlink fixture skipped: privilege not held. |
| 2026-12-01 | `$GO test -count=1 -timeout 10m -v -run '^(TestRecoveryActualReadBudget\|TestWindowsSQLiteJournalCrashMatrix)$' $P/cache` | `009-second-journal.log` | NTFS; exit 0, but the child emitted runtime deadlock messages. This run is not credited as forced-termination evidence. Replaced the indefinite empty select with a timed wait before repeating. |
| 2026-12-01 | `$GO test -count=1 -timeout 3m -v -skip ^TestWindowsEnforcedAllocation$ $P/cache` | `009-second-cache-final.log` | NTFS; exit 0, 8 fill/removal and 7 replacement checkpoints, 7 further kills during recovery, 5 budget cases, 2 maintenance batches, and all existing prototype tests passed. |
| 2026-12-01 | `$GO test -count=1 -timeout 3m -v -run 'TestWALStaysWithinItsLimit\|TestDisk' ./internal/store` | `009-second-store.log` | Exit 0, five existing store guard tests. |
| 2026-12-01 | `$GO test -count=1 -timeout 2m -v -run '^(TestRetirementOrderOfAConnectedRun\|TestQuietStopPassesAfterACleanRetirement\|TestSimulatorIngestStoresAHistoryChunkDownloadedFromTheMediaPath\|TestMediaHTTPSendUploadBound)$' ./internal/wa` | `009-second-wa.log` | Exit 0, four existing baseline tests and two upload subtests. |
| 2026-12-01 | `$FMT -w "$P"/network/{bounds,stream}_test.go "$P"/cache/{allocation_windows,journal_crash_windows,recovery_reads,maintenance}_test.go "$P"/private/refusal_windows_test.go` | `009-second-format.log` | Exit 0. |
| 2026-12-01 | `$FMT -w "$P"/network/bounds_test.go "$P"/cache/journal_crash_windows_test.go` | `009-second-format-final.log` | Exit 0. |
| 2026-12-01 | `$FMT -l . $P` | `009-second-gofmt-check.log` | Exit 0, no output. |
| 2026-12-01 | `$GO vet $P/network $P/private $P/cache` | `009-second-vet.log` | Windows/amd64 exit 0. |
| 2026-12-01 | `GOOS=linux GOARCH=amd64 $GO vet $P/private` | `009-second-vet-linux.log` | Cross-vet exit 0. |
| 2026-12-01 | `GOOS=darwin GOARCH=arm64 $GO vet $P/private` | `009-second-vet-darwin.log` | Cross-vet exit 0. |

**Allocation:** The new probe refuses without native geometry. Its positive branch reserves cluster-rounded data plus one native MFT record and a 64 KiB margin per short directory entry to allow for index growth during rename. It calls the SQLite reservation path with known charges, uses `FileAllocationInfo` before writing, and compares handle-reported allocated bytes to the reservation at each mutation. That branch, including native overrun cleanup and the over-cap pre-create case, was not reached on this runner: no cluster or record value was available. Do not substitute guessed geometry or elevate implicitly. The owner must decide what unprivileged geometry source or write-disable policy to use, and whether T018 allows explicit `FileAllocationInfo` while forbidding the pin's implicit `*os.File` preallocation.

**Network:** The pinned API accepted valid media and rejected independently corrupted encrypted digest, MAC, and plaintext digest. No hosts returned nil with zero dials and an empty stage; a caller needs positive transfer evidence. Fixture certificates name the requested hosts and test DNS names map only to the loopback listener. The attachment probe refused scheme, port, unknown and suffix-confused hosts, wrong path, Host mismatch and credentials before dial. It rejected gzip, redirect, and oversized headers without following a redirect or using the configured proxy. It exercised the 64 KiB configured header limit with an over-limit fixture, not an exact-boundary header pair. Chunked bodies stopped at 16,777,216 bytes per attempt, totaling 50,331,648 bytes, with three actual GETs/dials and no fourth. A separate host switch and retry produced actual body counts `[1024 0 58]` and stage lengths before reset `[0 1024 0]`, ending with authenticated plaintext. The 10 s configured stalled-body timeout returned after 10.0008339 s on the confirming run. GC-baselined, 1 ms sampled incremental process `HeapAlloc` peaked at 269,928 bytes for 1 byte of plaintext and 626,496 bytes for 15 MiB, below the 8 MiB threshold for those samples. This is not continuous peak or failed-retry heap coverage. Transfer cancellation passed; production stop order, quiet stop, history and upload passed separately as baseline regressions. Attachment retirement through the production owner was not attempted because the feature adapter is not present and modifying production is out of scope.

**Private storage:** Hard links, a junction reparse point, and a directory in place of a file were refused with the target content unchanged. A temporary Everyone-read ACL produced the existing quoted `icacls` remediation and was still refused on recheck; the command was not run. The probe refused missing and wrong marker streams and a substituted root, with both targets preserved. These ownership refusal cases do not demonstrate race-safe integration with mutation. The native symlink case could not be created, and actual unsupported marker primitives were not exercised apart from the missing-marker and unavailable-allocation checks.

**Cache:** Killed-child SQLite cases include reservation, creation before ownership is journaled, staged/verified, rename, ready, removing and removed, plus replacement on both sides of commit and a second interruption during recovery. Charges survived interruption; the model retained an unexplained stage and restored the appropriate old/new content. It uses synthetic byte identity, not native protected marker/handle-relative replay. Budget tests read 33,554,432 real bytes from two objects, checked byte and object boundaries and used injected time for the 10 s deadline; actual blocked I/O and elapsed deadline overruns were not demonstrated. Eight contenders made 321,024 simulated admission attempts (319,950 busy) while maintenance advanced across two batches reading 15,728,640 and 2,097,152 bytes. This is probe-level scheduling, not production cadence or admission integration. Retention-off quota and store 512 MiB headroom/WAL guards passed independently; joint cache/store enforcement remains untested.

## Allocation Probe Fix and Owner Decisions

The second pass read NTFS geometry by opening the volume device (`\?\Volume{…}`), which needs administrator rights, so the probe stopped before its positive path. NTFS answers `FSCTL_GET_NTFS_VOLUME_DATA` on any open handle on the volume. The probe now sends it through the handle it already holds to the private cache directory. In a separate scratch check from a non-elevated shell (`net session` exit 2), a directory handle opened with no access rights returned cluster 4096 and file record 1024 on both `C:` and `D:`, and `GetDiskFreeSpaceW` agreed on the cluster size. A new test, `TestWindowsAllocationOverrunAborts`, writes past a deliberately small reservation; it fails if the per-write check does not see the excess.

| Date (UTC) | Command (`CGO_ENABLED=0`, Windows/amd64, NTFS, not elevated) | Result |
| --- | --- | --- |
| 2026-12-01 | `go vet ./specs/009-media-download-cache/testdata/feasibility/cache`; `gofmt -l specs/` | Exit 0; gofmt printed nothing. |
| 2026-12-01 | `go test -count=3 -timeout 3m -v -run '^TestWindows(EnforcedAllocation\|AllocationOverrunAborts)$' ./specs/009-media-download-cache/testdata/feasibility/cache` | Exit 0, both tests passed in all three runs. Enforced reservation: 1,480 samples over write, overwrite, truncate, both no-replace renames and rollback removal; allocation peaked exactly at the reservations (16,777,216 stage, 15,728,640 rollback) and never above. Total charge 32,638,976 bytes (cluster-rounded data, one 1,024-byte record and a 65,536-byte directory margin per object), within the 2 GiB cap; an over-cap reservation was denied before any file was created. Overrun: with a 1,048,576-byte reservation the check saw a 32,768-byte excess after 1,081,344 bytes written, one chunk past the reservation; the aborted fill left no stage and no charge. |
| 2026-12-01 | `go test -count=1 -timeout 5m ./specs/009-media-download-cache/testdata/feasibility/cache` | Exit 0, whole package. |

The first pass's 640–896 KiB excess over logical sizes came from NTFS growing the files on its own; with the allocation set before writing, no sample exceeded it. Sampling still cannot see inside a single native call, which is why production checks after every write and aborts on excess. The overrun's 32 KiB excess fits within the per-object margin, but only one overrun size was exercised. This is NTFS on Windows only; Linux and macOS need their own explicit-allocation evidence in T005.

**Owner decisions (2026-12-01):**

1. Production may set the stage allocation explicitly (`FileAllocationInfo` on Windows, or the platform's equivalent), check the allocated size after every write and abort on excess. It must not rely on implicit growth, sparse files or compression. T018 in `tasks.md` now says so.
2. End-to-end retirement of an attachment transfer (session retirement during a real download, with stop order and the quiet-stop check) needs the production adapter, so it is deferred to the implementation tests T014 and T018 and is not a feasibility item. Feasibility covers it with the active-transfer cancellation probe and the existing retirement, quiet-stop, history and upload regressions recorded above.

**Response-header boundary:** `TestAttachmentProbeHeaderBoundary` has the loopback handler write the raw HTTP/1.1 response itself, so the header block (status line through the blank line ending the headers) has an exact size. Go's `MaxResponseHeaderBytes` counts those bytes as read from the connection; a body byte read ahead in the same read would also count, which can only refuse earlier.

| Date (UTC) | Command (`CGO_ENABLED=0`, Windows/amd64) | Result |
| --- | --- | --- |
| 2026-12-01 | `go test -count=3 -timeout 2m -v -run '^TestAttachmentProbeHeaderBoundary$' ./specs/009-media-download-cache/testdata/feasibility/network` | Exit 0 in all three runs: a 65,536-byte header block was accepted and a 65,537-byte block refused with `server response headers exceeded`, each with one dial and one GET. |
| 2026-12-01 | `go test -count=1 -timeout 3m ./specs/009-media-download-cache/testdata/feasibility/network` | Exit 0, whole package. |
| 2026-12-01 | `GOOS=linux GOARCH=amd64` and `GOOS=darwin GOARCH=amd64` `go vet` of the network, cache and private probe packages | Exit 0 for both; compile checks only, not native runs. |

Still open before `Verified`: symlink refusal (needs a privilege this account lacks; the `windows-latest` CI runner can create symlinks), and T005's native Linux and macOS runs.

## Native CI Evidence

`$P` is `./specs/009-media-download-cache/testdata/feasibility`. Command exit codes were captured without a pipe. The
temporary job sets `CGO_ENABLED=0` and `GOFLAGS=-p=1` and runs `go vet $P/network $P/private $P/cache` and
`go test -count=1 -v -timeout 20m $P/network $P/private $P/cache`. The `feasibility-009-<runner>` artifacts retain the
environment, vet and verbose test output, and both exit codes. No probe uses a real account or a non-loopback service.

| Date (UTC) | Local command | Platform / result |
| --- | --- | --- |
| 2026-12-01 | `go version`; `go env GOMODCACHE GOROOT CGO_ENABLED GOWORK`; `net session` | First two exit 0, Go 1.27.4, CGO off, no workspace override. `net session` exit 2, access denied. |
| 2026-12-01 | `go vet $P/network $P/private $P/cache`, `GOOS/GOARCH` set to `windows/amd64`, `linux/amd64`, `linux/arm64`, `darwin/amd64`, `darwin/arm64` | Each exit 0, with all four Unix targets repeated after the final Unix assertion changes. Unix vet is compile-time evidence only. |
| 2026-12-01 | `go test -count=1 -v -timeout 20m $P/network`, then `$P/private`, then `$P/cache` in separate invocations | Windows/amd64, NTFS, not elevated. Three exits 0. Network: 11 top-level passes, 20 including subtests. Private: 7 top-level passes, 14 including subtests, 1 symlink subtest skipped (privilege not held). Cache: 13 top-level passes, 46 including subtests. The private and cache totals each include one no-op child entry point in the parent. |
| 2026-12-01 | `gofmt -w` on the changed test files; `gofmt -l . $P`; `gofmt -l .`; `git diff --cached --check`; `git ls-files --eol` | Exit 0. The intermediate listing after tightening the refusal assertions found one file; after formatting the final listing was empty. No CRLF or mixed tracked worktree line endings. |

The local Windows runs used the cached Go binary and offline environment described above. The allocation probe saw
1,480 samples, peaks of 16,777,216 and 15,728,640 bytes, and a forced 32,768-byte excess after 1,081,344 bytes, with
no stage or charge after abort. The network heap samples were 272,560 and 603,744 bytes. Startup read and maintenance
limits are still probe-level, with an injected startup clock and synthetic contention. The native namespace test and
the SQLite crash matrix are separate: the latter does not bind journal replay to native identity and xattrs.

Counts below include subtests and no-op child entry points; the three package counts are in network/private/cache
order. Unix hosted accounts were not root but had passwordless sudo; Windows CI ran elevated. These jobs are not
evidence for deployment under an unprivileged account. The local Windows run supplies that evidence only for the
cases it exercised.

| Date (UTC) | Workflow run | Commit | OS / architecture / filesystem | Elevation | Vet / test exits; counts | Result and scope |
| --- | --- | --- | --- | --- | --- | --- |
| 2026-12-01 | [46556124242](https://github.com/tiger-seo/whatsapp-mcp/actions/runs/46556124242) | `b958569` | Windows/amd64, NTFS | Elevated | 0 / 0; 20 / 15 / 46 passed, no skips | Symlink refusal passed as well as hard link, junction, directory, ACL and ownership refusals. Four namespace crash checkpoints. 1,480 allocation samples, peaks 16,777,216 / 15,728,640 bytes, 32,768-byte excess after 1,081,344 bytes and cleanup. |
| 2026-12-01 | [46556124242](https://github.com/tiger-seo/whatsapp-mcp/actions/runs/46556124242) | `b958569` | Linux/amd64, ext4 | EUID 1001, passwordless sudo | 0 / 0; 20 / 13 / 46 passed, no skips | Native no-replace, xattr, refusal and four namespace crash checkpoints. 1,481 allocation samples, peaks 16,777,216 / 15,728,640 bytes, charged 32,645,120 bytes in the prototype. Forced excess and abort at 1,081,344 bytes, 32,768 bytes over reservation. |
| 2026-12-01 | [46556124242](https://github.com/tiger-seo/whatsapp-mcp/actions/runs/46556124242) | `b958569` | macOS/arm64, APFS | EUID 501, passwordless sudo | 0 / 0; 20 / 13 / 46 passed, no skips | Native no-replace, xattr, refusal and four namespace crash checkpoints. 1,481 samples, same peaks and charge as ext4. Forced excess and abort at 1,081,344 bytes, 32,768 bytes over reservation. |

The regular `check`, three `test`, and three `real ffmpeg` jobs on that push all passed; schedule/dispatch-only
heavy tests did not run. Each native cache suite covered eight fill/removal crashes, seven replacement crashes
and seven additional kills during recovery. Each network suite covered the three-attempt, body/header and stalled
body bounds, interrupted streaming, authentication failures, stage reset, no-host and loopback confinement cases.
Peak sampled incremental heap (1 byte / 15 MiB of plaintext) was 265,520 / 591,448 bytes on NTFS, 266,888 / 611,104
on ext4, and 265,968 / 620,080 on APFS. This is not continuous peak or failed-retry heap evidence. Adapter retirement
remains owner-deferred to T014/T018.

All three allocation probes rejected the over-cap reservation before creating a stage. Unix probes allocated both
fresh exclusive inodes before writes, checked descriptor allocation and compression indicators, verified dense data
after writing, and did not accept pre-existing files or use clone operations. This excludes clone accounting from the
fixture; it does not measure private versus shared APFS extents of arbitrary existing files. Samples cannot establish
the maximum allocation inside a filesystem call, including APFS copy-on-write, or independently validate the metadata
allowance outside `st_blocks`. The unknown-filesystem rejection exists but was not exercised by these runner volumes.

The native private tests do not prove power-loss durability or race-proof Unix unlink against a concurrent writer
with the same UID. The SQLite crash model used fixture bytes rather than native identity/marker replay. The actual
read caps and two maintenance batches do not establish elapsed startup deadline enforcement against blocked I/O,
native low-space/`ENOSPC` admission, or combined store WAL/headroom and cache accounting. Native runs establish the
measured fixture controls, not every T002-T004 gate. The status stays **In progress** pending owner review of these
gaps and the supported-filesystem policy.

## Gate Close-out

### Owner decisions (2026-12-01)

3. **Supported filesystems:** cache writes only on NTFS (Windows), ext4 (Linux) and APFS (macOS). Every other
   filesystem is refused before reservation and stage creation. Linux reports ext2, ext3 and ext4 with one magic
   number; the required `fallocate` call is what should refuse the older two, and that was not demonstrated.
4. **Remaining gaps:** the three limits below are accepted, and the listed controls move to implementation tests.
   [The plan](plan.md#feasibility-and-review-gates) and T002-T005 in [tasks](tasks.md) were amended to say so.
5. **Reservation that moves the end of file:** keep the Linux and macOS probes as they are, and show that the pinned
   download works on a stage already extended to its reservation. T018 requires reserving again after every reset.

### Evidence added after the native run

| Date (UTC) | Command (`CGO_ENABLED=0`) | Result |
| --- | --- | --- |
| 2026-12-01 | `go test -count=1 -timeout 2m -run '^TestPinnedDownloadIntoExtendedStage$' $P/network` with a temporary, uncommitted `wrappedStage.Truncate` that does nothing | Windows/amd64; exit 1, `invalid media hmac`. The test detects a download that does not cut the extended file. The mutation was removed. |
| 2026-12-01 | `go test -count=3 -timeout 3m -v -run '^TestPinnedDownloadIntoExtendedStage$' $P/network` | Windows/amd64; exit 0 in all three runs. Stage extended to 16,777,216 bytes before each of three GETs (short body, 503, valid body); the file ended as the 139,298 plaintext bytes. |
| 2026-12-01 | `go test -count=1 -timeout 1m -v -run '^TestUnknownFilesystemRefused$' $P/cache` | Windows/amd64; exit 0. 15 injected operating system and filesystem names: three allowed, twelve refused. |
| 2026-12-01 | `gofmt -l .`; `go vet $P/network $P/private $P/cache` for `windows/amd64`, `linux/amd64`, `linux/arm64`, `darwin/amd64`, `darwin/arm64` | gofmt printed nothing; every command exit 0. Targets other than Windows/amd64 are compile checks only. |
| 2026-12-01 | `go test -count=1 -v -timeout 10m` of `$P/network`, `$P/private`, `$P/cache` in separate invocations | Windows/amd64, NTFS, not elevated; three exits 0. Top-level / including subtests: network 12 / 21, private 7 / 14 with the symlink subtest skipped (privilege not held), cache 14 / 47. |
| 2026-12-01 | WSL2 Ubuntu, Go 1.27.4, UID 1000, `TMPDIR=/var/tmp` on the ext family: the same three test commands, then `go vet` of the three packages | Every exit 0. Network 12 / 21, private 5 / 13, cache 14 / 47, no skips. Recorded as WSL2, not native Linux. |

These runs used the working tree committed together with this section. Since the native run at `b958569`, the changes
to the harness are: the three platform filesystem checks now call one shared function (`checkFilesystem`), and the two
tests above were added. This revision was **not** run on native Linux or on macOS; the native evidence for those
platforms is the run at `b958569`.

### Disposition of every T002-T004 control

"Native" means the run at `b958569` on Windows/NTFS, Linux/ext4 and macOS/APFS.

| Control | Disposition |
| --- | --- |
| Authenticated streaming, destination confinement, attempt, body, header and time ceilings, stage reset, no hosts | Demonstrated, native. Extended stage: Windows and WSL2 only. |
| Cancellation under media-discovery contention and during a transfer | Demonstrated, native. |
| Incremental live heap | Sampled for successful transfers of 1 byte and 15 MiB, native. Failed-retry heap: T014. |
| Retirement and quiet-stop order, history and upload unchanged | Existing regressions passed. Retirement during an attachment transfer: T014 and T018 (decision 2). |
| Pinned private root, exclusive create, no-replace rename, identity and marker, exact-object removal | Demonstrated, native. |
| Refusal of links, non-regular objects, unsafe ACL or mode, marker mismatch and root substitution | Demonstrated, native; the Windows symlink case only in the elevated CI run. |
| Fail-closed behaviour without a capability | Missing marker (native), unknown allocation (transaction model, and the earlier Windows geometry refusal) and unknown filesystem name (unit; no foreign volume was mounted) demonstrated. Unsupported marker primitive: T009. |
| Namespace persistence after a killed process | Demonstrated, four checkpoints, native. |
| Count, logical and allocation caps, pending and replacement charges, quota recovery with age off | Demonstrated in the transaction model; native charges are the probe's provisional margins. |
| Allocation bound per enabled filesystem | Sampled through the handle around each write, truncate and rename, with abort on excess, native. |
| Journal outcome across crashes, including during recovery | Demonstrated in the SQLite model with fixture bytes, native. Replay with native identity and markers: T012. |
| Startup recovery caps | Actual read-byte and object caps demonstrated; time cap with an injected clock. Deadline while an I/O call is blocked: T012. |
| Progress with a maximum-size file under contention | Demonstrated at probe level. Production cadence and admission: T021. |
| Store 512 MiB headroom and WAL guards | Existing store tests passed on their own. Real `ENOSPC` admission: T011. Joint store and cache accounting: T011 and T021. |

### Accepted limits (not demonstrated, not claimed)

- Power-loss durability. Only persistence through process termination was shown.
- A process of the same user racing a Unix unlink. [The data model](data-model.md#state-transitions) already gives no
  guarantee against same-user replacement.
- Allocation inside a single filesystem call (including APFS copy-on-write) and metadata not counted in `st_blocks` or
  by the NTFS handle query. The per-object margin is provisional, and production checks after every write.

No real account or non-loopback service was used.
