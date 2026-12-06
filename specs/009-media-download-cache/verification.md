# Feature 009 Verification

Feasibility evidence, accepted limits and the controls moved to implementation tests are in
[feasibility](feasibility.md#gate-close-out). The implementation is complete through T033; T034 was accepted by the owner on 2026-12-04 with departures from its
procedure, recorded [below](#owners-own-use-on-a-real-account-2026-12-04-and-t034-acceptance).

## Owner reviews

| Stage | Date | Commit | Verdict | Owner decision |
| --- | --- | --- | --- | --- |
| design | 2026-12-01 | 73cb836 | PASS | |
| code | 2026-12-03 | b6a24c4 | BLOCK | |
| code | 2026-12-03 | 9c7c0e1 | BLOCK | |
| code | 2026-12-03 | 9743a9d | BLOCK | |
| code | 2026-12-03 | b8f8ccf | PASS | |

## Design review findings

None blocks the next step. The reviewed files are unchanged, because changing them would need a new design review.

| Severity | Finding | State |
| --- | --- | --- |
| Low | T018 requires a new reservation after a reset only where the reservation call moves the end of file. The review inferred that NTFS might also drop an explicit reservation on truncation to zero. | Not reproduced on this host; see the check below. |
| Low | The plan says ext2 and ext3 are refused before reservation and stage creation, but the probe accepts the shared magic number and relies on `fallocate`, after the stage exists. | Open for T009. |
| Low | The final harness revision was not run on native Linux or macOS; that evidence is the run at `b958569`. | Open; disclosed in feasibility. |
| Low | The network probe ends the pin's retry loop after the third GET with `context.Canceled`. Another error would be retried until the deadline, and a real cancellation must stay distinguishable. | Open for T014 and T017. |
| Info | The filesystem restriction is not recorded in `spec.md` or the project specification's §8.11. | Open; owner's choice. |
| Info | The three accepted limits belong in this file's final limitations (T032) and in `OPERATIONS.md` for power loss (T030). | Open for T030 and T032. |
| Info | The spec's Security section could name F13 for the new migration. | Open. |

## Checks after the design review

| Date (UTC) | Check | Result |
| --- | --- | --- |
| 2026-12-01 | Scratch copy of `73cb836`, not committed: set a 16 MiB `FileAllocationInfo` reservation, then truncate to zero before any write, after 32 KiB and after 16 MiB, rewriting 16 MiB each time. `CGO_ENABLED=0 go test -count=3 -v -run '^TestScratchAllocationAfterReset$'` | Windows 10/amd64, NTFS, not elevated; exit 0. The reported allocation stayed 16,777,216 bytes after every reset, and no rewrite exceeded it. One host only. |
| 2026-12-01 | `.claude/hooks/owner-review-gate.sh` given a `speckit-implement` event, in the repository and, for the refusals, in a scratch clone | The PASS row above is allowed (no output). A `BLOCK` row, a `CONCERNS` row with a decision recorded, and a changed `feasibility.md` are each denied; the restored clone is allowed again. |

## Foundation Checks

2026-12-01 UTC, Windows/amd64 on NTFS, Go 1.27.4, working tree based on `54dbbd0`, `CGO_ENABLED=0`.
All fixtures were synthetic. These are component results, not an implementation or owner code verdict.

| Task | Command | Result |
| --- | --- | --- |
| T007 | `go test -count=1 ./internal/config` | Exit 0. Precedence, invalid-value and no-write cases passed. |
| T008 | `go test -run ^TestMediaCache -count=1 ./internal/store` | Exit 0. Three top-level tests cover journal transitions, exact/over quotas, SQLite reservation refusal, collision and stale association. Rejected reserves did not create a pending row. |
| T008 | `go test -run '^(TestMediaCache\|TestEmbedded\|TestDeviceRepairMigration\|TestOpen\|TestMigrate\|TestInspect\|TestPreflight\|TestStatus)' -count=1 ./internal/store ./cmd/whatsapp-mcp` | Exit 0 after updating baseline assertions for schema 4. |
| T010 | `go test ./internal/media/downloadapi` | Exit 0; compile check only. |
| T007, T008, T010 | `go vet ./internal/config ./internal/media/downloadapi ./internal/store ./cmd/whatsapp-mcp` | Exit 0. |

### Native cache and admission follow-up

2026-12-01 UTC, Windows/amd64 on NTFS, Go 1.27.4, working tree based on `98d4023`, `CGO_ENABLED=0`.
All tests used synthetic files or temporary SQLite data.

| Command | Result |
| --- | --- |
| `go test -run '^(TestCache\|TestDownloadCache\|TestMediaCache)' -count=1 -timeout 2m ./internal/private ./internal/media ./internal/store` | Exit 0. Three cache filesystem tests, four admission tests, and three cache index tests. NTFS lifecycle exercised exclusive creation, explicit allocation, collision preservation, publish/reopen, marker mismatch refusal and handle deletion. Admission exercised slot ownership despite cancellation, deadline and free-space boundaries, simulated disk-full writes, and fresh disk admission before a WAL-backed reservation. |
| `go test -count=1 -timeout 2m ./internal/private ./internal/media` | Exit 0 for both packages. |
| `go vet ./internal/private ./internal/media ./internal/store` | Exit 0. |
| `go build ./internal/private ./internal/media` | Exit 0 for windows/amd64, linux/amd64, linux/arm64, darwin/amd64 and darwin/arm64. Cross-builds do not verify native filesystem behavior. |

T009 remains open: ext4 and APFS are not implemented, and Windows symlink creation was unavailable on
this host. The required native marker-failure and access-control matrix is incomplete. T011 remains open:
the real ENOSPC and combined WAL-pressure checks have not run. Crash recovery and all end-to-end download,
reuse and retention checks are not verified. No MCP download handler is registered. Code review and
separately authorized real-account acceptance have not run.

### Review regression checks

2026-12-01 UTC, Windows/amd64, Go 1.27.4, working tree based on `b5ba915`, `CGO_ENABLED=0`.

| Command | Result |
| --- | --- |
| `go test ./... -count=1 -timeout 30m` | Passed. All 11 packages with runnable tests passed, and `downloadapi` compiled the assertion against the pinned Whatsmeow file interface. The store package took 403.186 s. |
| `go vet ./...` | Exit 0. |
| `gofmt -l .` and `git diff --check` | Exit 0; no output from either. |

The full run covers the schema-version diagnostic and lock release, a stage allocation overrun still
within the aggregate peak, NTFS reserve refusal on wrong proof or smaller-than-EOF allocation, and
listing continuation past an invalid row at the batch boundary. The joint disk and SQLite reservation
helper is exercised by a test but is not wired into a download. T012/T029 still need to handle cleanup
when the existing SQLite disk guard refuses journal writes. Real `ENOSPC` and combined WAL-pressure
checks remain unverified.

### Native filesystem and disk pressure follow-up

2026-12-01 UTC, working tree based on `a896dac`, Go 1.27.4, `CGO_ENABLED=0`. All fixtures were synthetic.

| Check | Result |
| --- | --- |
| Windows/amd64 NTFS: `go test -count=1 -v -run '^TestCache' ./internal/private` | Exit 0; four tests. The new refusals cover a junction, unsafe ACLs without automatic repair, an injected unsupported marker primitive, a hard link and a directory at a file name. Windows symlink creation still requires an unavailable privilege; junction refusal did run. A separate unrelated identity was not used. |
| WSL2 Linux/amd64 with `TMPDIR=/var/tmp` on ext4: `go test -count=1 -v -run '^TestCache' ./internal/private` | Exit 0; two tests. Covers ext4 lifecycle, retry allocation, no-replace and marker checks, mode, alias and root substitution refusals, and tmpfs refusal within WSL2. The ext2/ext3 mount-record cases are synthetic. This is not native Linux evidence. |
| Windows cross-compiling for Darwin/amd64: `go test -exec true -run '^$' ./internal/private ./internal/media` | Exit 0; both test packages compiled. APFS behavior was not exercised. |
| Windows: `go test ./... -count=1 -timeout 30m` | Exit 0; all packages passed. The store package took 438.101 s. The opt-in real disk-full test was skipped because no isolated volume was supplied. |
| Windows: `go vet ./...`, `gofmt -l .`, `git diff --check` | Exit 0; no diagnostics or formatting differences. |

The combined pressure test pinned a real 68,503,272-byte SQLite WAL, verified that tool reads were refused and
the committed cache charge remained intact, and exercised low-headroom refusal and resumed writes using simulated
free-space and stage-allocation values. It does not establish aggregate cache quota boundaries under WAL pressure.

To exercise actual disk-full independently of WAL pressure, set `WA_CACHE_DISKFULL_PARENT` to an absolute, trusted
directory on an owner-prepared disposable NTFS, ext4 or APFS volume no larger than 512 MiB with at least 1 MiB but
less than 16 MiB available. Run `go test -count=1 -v -run '^TestDownloadCacheRealDiskFull$' ./internal/media`.
The test creates a private temporary directory, checks that measured low space prevents a reservation and stage,
then separately attempts one native 16 MiB allocation to capture the disk-full result. It does not provision or fill
a volume. No real disk-full run was performed on any platform.

T009 and T011 remain unchecked. Native Linux and macOS refusal/permission evidence and unrelated-identity access
checks are outstanding, along with real disk-full evidence. Non-default ext4 allocation geometry (such as bigalloc)
was not exercised. T012 has not started; see the [foundation handoff](tasks.md#current-state-foundation-handoff).

### Journal recovery and combined quota follow-up

2026-12-01 UTC, working tree based on `a896dac`, Go 1.27.4, `CGO_ENABLED=0`. All fixtures were synthetic.

| Check | Result |
| --- | --- |
| Windows/amd64 on NTFS: `go test ./... -count=1 -timeout 30m` | Exit 0. All packages passed; the store package took 437.608 s. Recovery exercised native identity and ownership markers through nine killed-process checkpoints, six replacement replay cases, ambiguous reservation commit, simulated journal-write refusal under low disk, actual-byte budget boundaries and a blocked I/O call that retained the slot past the deadline. The native disk-full fixture was not configured. |
| Windows/amd64 on NTFS: `go test -count=1 -v -run '^TestCache' ./internal/private` | Exit 0; five top-level tests. Includes inspection of the pinned root and native stage security descriptors under a parent granting Users read access. It is not an attempted open by another Windows identity. |
| WSL2 Linux/amd64 ext4 with `TMPDIR=/var/tmp`: `go test -count=1 -v -run '^Test(Cache\|DownloadCache)' ./internal/private ./internal/media` | Exit 0; four private tests and eleven runnable media tests including the crash child entry point. Real disk-full skipped. This run includes refusal of nonprivate roots and writable ancestors without permission changes, journal replay and a real 68,589,792-byte pinned SQLite WAL. It is not native Linux evidence. |
| Windows cross-compiling for Darwin/amd64: `go test -exec true -run '^$' ./internal/private ./internal/media` | Exit 0; compiled only. |
| Windows: `go vet ./...`, `gofmt -l .`, `git diff --check` | Exit 0; no diagnostics or formatting differences. |

Under pinned WAL pressure, cache admission retained both charges, accepted exact aggregate allocation and free-space
boundaries, and refused an additional allocation byte without leaving a reservation. Free-space and retained charges
for the exact/over boundary are synthetic. Recovery respected the guarded journal writer: a refused cleanup write
retained its charge after native removal, and replay released the charge only after confirming absence and syncing the
directory. No CLI startup wiring or real-account activity took place.

Still not verified: T009 native Linux and macOS filesystem and access denial, effective access denial by an unrelated
identity, and non-default ext4 allocation geometry; T011 real disk-full on a disposable supported volume; T012 native
Linux and macOS killed-process replay. Windows symlink creation is unavailable on this account; NTFS junction refusal
was exercised. The three task boxes remain open for this evidence, not because T012 code is missing.

### Unix Identity Acceptance Fixture

2026-12-01 UTC, working tree based on `940511e`, Go 1.27.4, `CGO_ENABLED=0`.
`TestCacheUnixDeniesUnrelatedIdentity` creates a synthetic cache stage and runs a child as UID/GID 65534.
It checks a readable control in the same parent, refuses stage reads and writes and new cache entries,
and verifies that the stage contents and directory are unchanged. It requires a native runner already
authorized to assign child credentials, and a supported `WA_CACHE_TEST_PARENT` traversable by that UID.
It does not create accounts or change privileges on the host.

| Check | Result |
| --- | --- |
| WSL2 ext4: `go test -count=1 -v -run '^TestCache' ./internal/private` | Exit 0; four passed, one skipped. The current unprivileged runner cannot start a child with a different UID. |
| Darwin/amd64 cross-compilation: `go test -exec true -run '^$' ./internal/private` | Exit 0; compiled only. |
| `git diff --check` | Exit 0. |

Native unrelated-identity denial, real disk-full, and native Linux/macOS replay remain unverified. No task
markers changed, and T013 did not start because the foundation checkpoint still requires this evidence.

### Foundation Gate Rerun

2026-12-01 UTC, Windows/amd64 on NTFS, Go 1.27.4, working tree based on `940511e`, `CGO_ENABLED=0`.
`go test -count=1 -v -run '^(TestCache|TestDownloadCache)' -timeout 2m ./internal/private ./internal/media`
exited 0: five private and eleven media top-level tests passed, including nine killed-process replay cases,
six replacement replay cases, the blocked-I/O deadline check, and admission with a 68,589,792-byte pinned WAL.
The real disk-full test skipped because no isolated volume was configured. The Windows symlink case could
not run without the required privilege; the junction refusal passed. ACL inspection did not exercise access
from an unrelated Windows identity. This rerun does not close T009, T011, or T012.

### Native Foundation CI Fixture

2026-12-01 UTC, local Windows/amd64, Go 1.27.4, working tree based on `940511e`, `CGO_ENABLED=0`.
The temporary `media-cache-foundation` matrix in `.github/workflows/ci.yml` runs on pushes to the Feature 009
branch. It mounts disposable ext4, APFS and NTFS images, tests OS-level denial with a distinct identity,
and requires explicit passing evidence for disk-full allocation and all nine killed-process replay points.
The mount and account setup scripts refuse local execution and clean up their fixtures on hosted runners.

| Command | Local result |
| --- | --- |
| `go test -count=1 -timeout 2m -v -run '^(TestCache\|TestDownloadCache)' ./internal/private ./internal/media` | Exit 0; five private and eleven media top-level tests passed. The new Windows unrelated-account test and the native disk-full test skipped because their fixtures were not configured. |
| `go vet ./internal/private ./internal/media` | Exit 0. |
| `go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.7 .github/workflows/ci.yml` | Exit 0. Both runner scripts also passed syntax checks and refused execution outside a hosted runner. |

The new matrix has not run. Retain the hosted run ID, tested commit, per-platform outputs, and any remaining
limitations here before marking T009, T011 or T012 complete. No real account or local host disk was modified.

### First Hosted Foundation Run

2026-12-01 UTC, [run 46699210375](https://github.com/tiger-seo/whatsapp-mcp/actions/runs/46699210375),
commit `faf1e6a`, Go 1.27.4, `CGO_ENABLED=0`. Overall result: failure. All fixtures were synthetic.

| Native fixture | Command and result |
| --- | --- |
| Linux/amd64, ext4 | `media.test -test.count=1 -test.timeout=5m -test.v -test.run '^(TestCache\|TestDownloadCache)'` exited 0. All nine killed-process cases passed; the blocked-I/O deadline test passed in 2.04 s. Private-file lifecycle and WAL pressure also passed. The separate unrelated-UID invocation exited 1 at ancestor validation before it launched the child. |
| Darwin/arm64, APFS | Same commands and results; nine replay cases passed and the blocked-I/O test passed in 2.01 s. Private-file lifecycle and WAL pressure passed. The unrelated-UID invocation exited 1 at ancestor validation. |
| Windows/amd64, NTFS recovery fixture | `go test -count=1 -timeout 5m -v -run '^(TestCache\|TestDownloadCache)' ./internal/private ./internal/media` exited 1. The media package passed all nine replay cases and the blocked-I/O test (2.12 s), but the private package failed root-binding checks. The separate ordinary Windows job explicitly reported ReFS at its hardcoded `D:\wa-tmp` path. |

This closes T012. Real `ENOSPC` did not run on any platform. Unrelated-user access denial remains unverified.
The corrected fixtures give the Unix privileged test root-owned ancestors and select direct NTFS temporary paths on
Windows without changing the product's filesystem checks. T009 and T011 remain open pending the hosted rerun.

### Hosted Foundation Rerun

2026-12-01 UTC, [run 46722040536](https://github.com/tiger-seo/whatsapp-mcp/actions/runs/46722040536),
commit `f14314e`, Go 1.27.4, `CGO_ENABLED=0`. The native Linux and macOS jobs exited 0; the Windows job exited 1.

| Native fixture | Result |
| --- | --- |
| Linux/amd64, ext4 | `TestCacheUnixDeniesUnrelatedIdentity` and `TestDownloadCacheRealDiskFull` passed. Native allocation returned `ENOSPC` with 8,388,608 bytes available. |
| Darwin/arm64, APFS | The same two tests passed. Native allocation returned `ENOSPC` with 8,396,800 bytes available. |
| Windows/amd64, NTFS | Native lifecycle and journal replay passed. `TestCacheWindowsCreatedACL` failed in both the focused job and the full Windows suite because the elevated runner's root and stage were owned by built-in Administrators. The focused job stopped before the unrelated-account and disk-full fixtures. |

Locally on Windows/amd64 with `CGO_ENABLED=0`, `go test -count=1 -v -run '^TestCache' ./internal/private`
exited 0 after updating the ACL test to recognize built-in Administrators ownership. Five top-level tests passed;
one skipped because the unrelated-account fixture was not available. The test still checks the exact access
allowlist for both the root and stage. The elevated runner case and remaining Windows fixtures need a hosted rerun.

### Native Foundation Closeout

2026-12-01 UTC, [run 46729584414](https://github.com/tiger-seo/whatsapp-mcp/actions/runs/46729584414),
commit `410aded`, Go 1.27.4, `CGO_ENABLED=0`. The Windows/amd64 NTFS job exited 0: both elevated-owner ACL checks,
`TestCacheWindowsDeniesUnrelatedIdentity`, and `TestDownloadCacheRealDiskFull` passed. Native allocation returned
disk full with 8,388,608 bytes available. The Linux/amd64 ext4 job repeated its access-denial and disk-full passes.
The macOS/arm64 APFS job repeated its access-denial pass, but the image prefill itself hit `ENOSPC` before invoking
the allocation test. APFS allocation acceptance comes from run `46722040536` above; no native cache code changed
between runs. Together these runs close T009 and T011. Non-default ext4 allocation geometries were not exercised.

The follow-up changes only test infrastructure. The Unix fixture now leaves space for filesystem metadata, fills
in bounded steps, and checks the final free-space window before invoking the unchanged native test. The Linux
regression run separately timed out in `TestMCPStdioOfflineRead/warn`. Its discovery helper no longer reuses
request IDs while the guard may still hold them. On local Windows/amd64,
`go test -count=50 -timeout 2m -run '^TestMCPStdioOfflineRead$' ./cmd/whatsapp-mcp` exited 0 (32.442 s).
The original timeout did not reproduce in 35 local runs before the fix. A hosted rerun is still needed to verify
the updated APFS fixture and Linux stdio integration together.

2026-12-01 UTC: `gh run view 46735444702 --json status,conclusion,headSha,url,jobs` confirmed
[run 46735444702](https://github.com/tiger-seo/whatsapp-mcp/actions/runs/46735444702) passed at `cee5290`.
All three native foundation jobs exited successfully, including the updated APFS disk-full fixture.
The regular suites and real ffmpeg jobs passed on Linux, macOS, and Windows, as did the check job.
The scheduled heavy store job was skipped on this push. This verifies the APFS fixture and Linux stdio
regression together on the same commit.

## Phase 3 Checkpoint

2026-12-01 UTC, uncommitted working tree based on `2a1971a`, Go 1.27.4, `CGO_ENABLED=0`,
native Windows/amd64 on NTFS. All account and transport fixtures were synthetic.

| Command | Result |
| --- | --- |
| `go test -count=1 -run 'TestDownload' ./internal/media ./internal/mcp ./internal/wa ./cmd/whatsapp-mcp` | Exit 0: four packages. Four attachment types matched byte-for-byte through guarded SDK memory and the original in-process stdio harness (Go pipes, not OS pipes). Simulator cases exercised valid and failed authentication, response-policy rejection, retry reset, the three-GET ceiling and retirement during transfer. Absence reconciliation preserved a present entry and reclaimed an absent LID orphan; due-latch unit tests refused competing callers. |
| `go vet ./...`, `go mod verify`, `gofmt -l .`, `git diff --check` | Exit 0 for each; no formatting or whitespace findings. |
| `go test ./... -count=1 -timeout 30m` | Not passing: `TestMCPMessageAcceptanceScale` timed out at 5 s in the `sparse_needle` and `not-present` cases. The CLI, config, media and private packages reported passing. |
| `go test ./internal/mcp -run ^TestMCPMessageAcceptanceScale$ -count=1 -timeout 5m` | Exit 0 in isolation, 37.156 s. This does not replace a clean full-suite run. |

### Acceptance Follow-Up

2026-12-01 UTC, working tree based on `ddd7eba`, Go 1.27.4, `CGO_ENABLED=0`, native Windows/amd64 on NTFS.

| Command | Result |
| --- | --- |
| `go test -count=1 -run '^TestDownload' ./internal/media ./internal/mcp ./internal/wa ./cmd/whatsapp-mcp` | Exit 0 in all four packages. The updated CLI harness used `os.Pipe`: four complete files, protocol-only stdout, no download admission while disabled, and no leftover stage after interruption. `serve` left the cache untouched; `--connect`, not yet implemented, was rejected. Guarded MCP distinguished bad metadata, changed association and journal blockers and retained unowned bytes. Recovery continued to return `busy` while a blocked operation held the slot past its deadline. |
| `go test ./internal/mcp -run '^TestDownload' -count=1` | Exit 0 after adding cancellation at the commit boundary: no cache row, stage or published file survived the failed request. |
| `go test ./internal/media -run '^TestDownloadSweep' -count=1` | Exit 0. The real scheduler refused 64 competing admissions across a due boundary and reclaimed a full SQLite allocation charge after confirmed absence. The charge was synthetic, not a multi-gigabyte test file. Cursor tests verified 16 rows per batch, 5 seconds to continue and 5 minutes to restart. |
| `go test -p 1 ./... -count=1 -timeout 30m` | Exit 0: 12 `ok` package results (one with no tests selected) and one package with no test files. The MCP suite passed, including both message-scale cases that timed out in the parallel run. CLI 229.005 s, MCP 202.263 s, store 305.336 s, WA 128.507 s. |
| `go vet ./...`, `gofmt -l .`, `git diff --check` | Exit 0; no formatting or whitespace findings. |

The transport fixture covered 64 KiB and 64 KiB + 1 response headers, stalled retry (11.004 s), and retirement
during discovery. Three failed attempts each staged 15,728,666 bytes; incremental `HeapAlloc` peaked at 1,117,656 bytes
in 1 ms samples, not a continuous peak measurement. The 16 and 48 MiB boundaries were verified at the production
body-accounting layer because 15 MiB plaintext cannot produce a body of those exact sizes end to end.

The serial full-suite rerun started while acceptance tests were being added. It is regression evidence for the
Phase 3 implementation; the focused runs above separately cover the final acceptance additions. Together with the
combined store/cache WAL and disk-headroom checks, this closes T021 on Windows. Native Linux/ext4 and macOS/APFS
Phase 3 tests and real-account acceptance were not run. This is not a release checkpoint.

## Phase 4 Checkpoint

2026-12-01 UTC, working tree based on `3409cf2`, Go 1.27.4, `CGO_ENABLED=0`, native Windows/amd64 on NTFS.
All media, messages and account operations were synthetic.

| Task | Command | Result |
| --- | --- | --- |
| T022, T024 | `go test -count=1 -v -run '^TestDownloadCacheGuardedReuse$' ./internal/mcp` | Exit 0 on the Phase 4 implementation. Against the Phase 3 service, the first repeated request returned `local_io` (exit 1). All 20 sequential hits on one 1 MiB attachment returned the same path, including 10 offline, with no further account admission. In the isolated run, 19 of 20 completed within 1 s (fastest 19.94 ms, slowest 2.129 s). A separate focused run measured 20 of 20 (fastest 9.00 ms, slowest 16.05 ms). |
| T022-T025 | `go test -p 1 -count=1 -timeout 5m -run '^TestDownload' ./internal/media ./internal/mcp ./internal/wa ./cmd/whatsapp-mcp` | Exit 0 in all four packages. Same-key and distinct-key overlap, due maintenance and active maintenance refused requests before lookup, cache mutation or account admission. Two equal-timestamp document messages in distinct chats retained only their separate verified files, independent of the sender filename. |
| T023-T025 | `go test -count=1 -run '^TestDownload(Hit\|Replacement\|CacheGuardedReuse)' ./internal/media ./internal/mcp` | Exit 0. Covered missing-file refetch, integrity and unsafe-object refusal, optional length and transport-only changes, association races and LID merges. Replacement preserved the old bytes and timestamp on failure, cancellation and a second association change. An ambiguous commit was resolved by the durable row. A refused post-commit cleanup write retained the rollback charge but did not make the verified new file ineligible. |
| T025 | `TestDownloadReplacementProcessReplay` in the above runs | Four child processes were killed after the old move, after the new move, just before the committing write, and just after commit. Both charges survived each interruption. Recovery kept the original bytes and timestamp in the first three cases and the new file in the last, then cleared the rollback charge and work names. This is process-crash evidence, not power-loss evidence. |
| Static | `go vet ./...`, `go mod verify`, `gofmt -l .`, `git diff --check` | Exit 0; module checksums verified and no diagnostics or formatting differences. |
| Full regression | `go test -p 1 ./... -count=1 -timeout 30m` | Not passing. Five `TestMCPPipeNative` cases timed out waiting for `stdin-entered`; MCP, media, private and the other packages reported before the run was stopped passed. No complete full-suite result. |
| CLI follow-up | `go test -count=1 -v -run '^TestMCPPipeNative$/^(all_blocked_stdout\|closed_stdout\|client_cancel\|stderr_blocked_operation\|stderr_blocked_drain)$' ./cmd/whatsapp-mcp` | Exit 0; all five passed on retry (54.26 s). Before this retry, `closed_stdout` timed out once in isolation on the working tree and passed once on an archived `3409cf2` baseline. The cause was not established, and the selected rerun does not replace a passing full suite. |

Native Linux/ext4, macOS/APFS, and real-account behavior were not verified for this phase. Retention and the release
acceptance matrix are later tasks.

## Phase 5 Checkpoint

2026-12-01 UTC, uncommitted working tree based on `e7d929e`, Go 1.27.4, `CGO_ENABLED=0`, native Windows/amd64 on NTFS.
All messages, attachments and account operations were synthetic.

- T026-T029: `go test -p 1 -count=1 -timeout 5m -run '^Test.*(Download|MediaCache|Retention)' ./internal/config ./internal/private ./internal/store ./internal/media ./internal/mcp ./internal/wa ./cmd/whatsapp-mcp` exited 0; six packages ran matching tests, and `internal/private` reported no matching tests. The five retention tests cover six cutoff cases, expiry during hit verification, 19 indexed rows with one 15 MiB file and byte-budget deferral, a blocked two-second batch, and recovery with the journaled file both still present and already absent after an injected removal failure. A failed row retained its charge and did not starve the following row. The unrelated file and stored message were preserved.
- Native stdio covered five configurations: omitted retention, explicit zero, enabled refresh, disabled downloads with startup and continuing cleanup, and shutdown during a blocked sweep. A refresh fetched once and reused the fresh file; an unavailable source returned no path and left no stale copy. The tampered expired file was neither served nor removed and did not cause a fetch. A contending download returned `busy` while message reads still worked, and the data lock stayed held until the sweep returned. Warnings contained neither raw injected errors nor attachment data; stdout stayed protocol-only.
- `go vet ./...`, `go mod verify`, and `gofmt -l .` exited 0. The module verification retry completed after the first invocation reached its tool timeout.
- `go test ./... -count=1 -timeout 30m` did not pass. A new pipe fixture initially raced MCP response-credit release; it now retries only the transport-level credit error and passed in the focused run above. The full run also reported timeouts in `TestMCPPipeNative`, `TestMCPMessageAcceptanceScale`, and `TestMessageBudgetContextRows` before it was stopped. Follow-up `go test -p 1 -count=1 -timeout 5m -run '^Test(MCPPipeNative|MCPMessageAcceptanceScale|MessageBudgetContextRows)$' ./internal/mcp ./cmd/whatsapp-mcp` exited 1 overall: the CLI suite passed, and the `sparse_needle` and `not-present` scale cases still exceeded the 5 s read deadline. No clean full-suite result is claimed.

Native Linux/ext4, macOS/APFS, process or power loss during age removal, and real-account behavior were not verified
in this phase. Removal recovery here used injected failures followed by a service reopen on NTFS, not a killed process.
The release matrix and code review remain open.

## Final Phase: Local Validation

2026-12-01 UTC, application source at `eee575c`, Go 1.27.4, `CGO_ENABLED=0`, native Windows/amd64 on NTFS.
All acceptance fixtures were synthetic. The operator documentation and task markers are working-tree changes only.

| Check | Result |
| --- | --- |
| `go test -list 'Test.*(Download\|MediaCache\|Retention)' ./internal/config ./internal/private ./internal/store ./internal/media ./internal/mcp ./internal/wa ./cmd/whatsapp-mcp` | Exit 0. Lists config, index, media, MCP, simulator and stdio tests; native filesystem cases require the `TestCache` selector. |
| `go test -p 1 -count=1 -run '^(TestCache\|Test.*(Download\|MediaCache\|Retention))' ./internal/config ./internal/private ./internal/store ./internal/media ./internal/mcp ./internal/wa ./cmd/whatsapp-mcp` | Exit 0 on retry with `TEMP`, `TMP` and `GOTMPDIR` on a roomy NTFS volume. All seven packages passed. The first run on the nearly full volume failed at the SQLite reserve and CLI link. The unrelated-account and isolated disk-full fixtures were not configured for this local run. |
| `go vet ./...`, `gofmt -l .`, `go mod verify` | Exit 0; no vet or format findings, all modules verified. The first module verification reached the tool timeout; the retry completed. |
| `go run golang.org/x/vuln/cmd/govulncheck@v1.9.0 ./...` | Exit 0; no vulnerabilities found in this scan. |
| `go vet ./...` and `go build -o NUL ./cmd/whatsapp-mcp` per target | Exit 0 on windows/amd64, linux/amd64, linux/arm64, darwin/amd64 and darwin/arm64. Non-Windows targets were cross-built, not run natively. |

The first `go test ./... -count=1 -timeout 30m` was stopped after failures including the disk guard refusing
SQLite opens on the near-full test volume. That attempt is not a clean full-suite result.
The same command on the roomier NTFS volume also failed. Four `TestMCPPipeNative` cases timed out waiting for
child events (`partial_stdin_eof`, `all_blocked_stdout`, `stderr_blocked_startup`, `stderr_blocked_drain`).
`TestMCPMessageAcceptanceScale` (`sparse_needle` and `not-present`) and `TestMessageBudgetContextRows` exceeded
the 5 s read deadline. `TestSendConvertLimitsStopTheTree/time_limit` did not observe its expected process startup.
The CLI, MCP and media packages reported `FAIL`; the run was then stopped before all package results returned.
These local failures were not root-caused. The hosted full-suite results below supply the passing regression evidence.

| Criterion | Local evidence and limits |
| --- | --- |
| SC-001 | Four synthetic attachment types matched exact bytes through guarded in-memory MCP and native Windows stdio. The pipe fixture checks protocol-only stdout and no usable partial stage after interruption. |
| SC-002 | `TestDownloadCacheGuardedReuse`: all 20 requests for the warmed 1 MiB attachment returned the same path without a new fetch, including 10 offline. All were within 1 s (fastest 13.7559 ms, slowest 86.3841 ms). Cross-chat and contention assertions passed. |
| SC-003 | Retention tests passed for just under, exactly at and over 24 h, omission and explicit zero, and continued maintenance with downloads disabled. Younger and unrelated files and the stored message were preserved. Removal recovery after an injected failure is not killed-process evidence for age removal. |
| SC-004 | Local denial, authentication, journal and replacement replay, WAL pressure, quota and shutdown cases passed in the focused run. `TestDownloadSimulatorHeaderBoundary` covered 65,536/65,537 bytes; `TestDownloadBodyAccountingBoundaries` covered exact and over per-attempt and cumulative cap at the accounting layer. `TestDownloadSimulatorFailedRetryHeap` measured 1,052,256 bytes of incremental sampled `HeapAlloc` across three 15,728,666-byte attempts, not a continuous peak. `TestDownloadSimulatorStalledAttempt` measured 11.0142117 s from the first attempt through retry, not an individual attempt duration. |
| SC-005 | Not verified: no real session setup, connection, image, voice note or document retrieval was performed. No test device or account data was created, so no unlink or test-directory cleanup is outstanding. |

The three accepted feasibility limits remain: no power-loss durability claim, no protection from a same-user
process racing a Unix unlink, and no bound on allocation inside one filesystem call or metadata that native
handle queries cannot count. Non-default ext4 allocation geometry is not verified. Hosted run
[46750155604](https://github.com/tiger-seo/whatsapp-mcp/actions/runs/46750155604) predates reuse and retention:
its native foundation and regular test jobs passed on all three platforms at `3409cf2`, but the overall run
failed with a cancelled macOS real-ffmpeg job. It cannot substitute for a current native release matrix or
an owner code review.

## Hosted Release Validation

[Run 46774781984, attempt 2](https://github.com/tiger-seo/whatsapp-mcp/actions/runs/46774781984/attempts/2)
finished successfully on 2026-12-02 UTC at `c89f62f`, with Go 1.27.4, `CGO_ENABLED=0` and synthetic fixtures.
Attempt 1 passed the Windows full suite but failed its separate `TestToolMessageLifecycleActualWALDrain` check:
the fixture observed 67,108,864 WAL bytes without crossing the drain threshold. The macOS main job was cancelled
before a runner was assigned; no cause is confirmed. Attempt 2 reran those two jobs without a source change;
the passing Linux, foundation, build and other jobs were retained from attempt 1.

| Check | Result |
| --- | --- |
| `go test -timeout 30m ./...` | Exit 0 on Windows/amd64, Linux/amd64 and macOS/arm64. The main Linux and macOS jobs also passed the native stdio diagnostic shutdown and integrated MCP pipe checks; Windows uses its native pipe tests in the full suite. |
| `go test -count=1 -timeout 5m -v ./internal/store ./internal/mcp ./cmd/whatsapp-mcp -run '^Test(MCPMessage\|ToolMessage)'` | Exit 0 on all three platforms, including the Windows WAL drain check on rerun. |
| `.github/scripts/media-cache-foundation.ps1` and `.github/scripts/media-cache-foundation.sh` | Exit 0 on NTFS, ext4 and APFS. Each job requires passing evidence for the nine killed-process recovery checkpoints, blocked-I/O deadline, unrelated-identity denial and disk-full allocation refusal. The Windows script runs `go test`; the Unix script runs native test binaries with `-test.count=1 -test.timeout=5m -test.v -test.run '^(TestCache\|TestDownloadCache)'`, then exercises the separate identity and disk-full fixtures. |
| Static checks, build targets and converter integration | The check job and all three real-FFmpeg jobs passed. The scheduled heavy store job was skipped on this push. |

This closes T031 and T032 with the local SC-001 through SC-004 evidence above. The Windows WAL failure did not
reproduce on rerun; that is not a root-cause finding. Power-loss behavior, non-default ext4 allocation geometry,
killed-process interruption during age removal, and real-account acceptance remain unverified. The owner code
review has not yet run.

## Code review fixes (2026-12-03)

The code review at `b6a24c4` returned `BLOCK`. The fixes address its Medium and two Low findings:

- A miss stops network and publication work 5 s before its 60 s deadline, so the abort runs with time left. If the
  abort still fails, the next download call retries recovery from the durable row instead of refusing fills until
  restart. `TestDownloadMissDeadlineLeavesCacheUsable` and `TestDownloadFailedAbortRetriedByNextRequest` cover this;
  each failed with its half of the fix removed (exit 1: "deadline left fills blocked"; "calls=1 blocked=true
  err=local_io") and passes with it.
- A refused `downloads` directory is logged at startup (`download_cache_recovery_failed`); a missing directory with
  downloads off stays quiet (`TestOpenDownloadsReportsRefusedRoot`, two cases).
- `OPERATIONS.md` documents that the low-disk guard also stops cleanup, the startup refusal and the deadline cleanup.
- Replacement stamps its age with the service clock rather than `time.Now()`.

Local checks on Windows/amd64, NTFS, `CGO_ENABLED=0`, on the working tree that became the fix commit:

| Command | Result |
| --- | --- |
| `gofmt -l .` | nothing printed |
| `go vet ./...`; `go vet ./internal/wa/testdata/cmd/session-check` | exit 0; exit 0 |
| `go mod verify` | exit 0 |
| five `go build` targets | exit 0 each |
| `go run golang.org/x/vuln/cmd/govulncheck@v1.9.0 ./...` | exit 0 |
| `go test ./internal/media -count=1 -run 'TestDownloadMissDeadline\|TestDownloadFailedAbort\|TestOpenDownloadsReportsRefusedRoot' -v` | exit 0, 3 tests (2 subtests) |
| `go test ./internal/media -count=1 -timeout 15m` | exit 0, 45.7 s |
| `go test ./... -count=1 -timeout 30m` | **not valid**: drive D: (TEMP) was full, 95 MiB free, below the store's 256 MiB reserve. `cmd/whatsapp-mcp` failed with `free disk space ... is below the reserve` and `low disk space`; the run was stopped. Not verified locally; rerun after freeing space or on hosted CI. |

### Second round (2026-12-03)

The review at `9c7c0e1` returned `BLOCK`: the per-request retry also re-ran a failed startup recovery, a failed
retry could widen the blocker to all hits, and no full suite or hosted CI covered the fix. The retry now runs only
after a failed runtime abort (`retryAbort`), and a failed retry keeps the blocker's earlier scope. New tests:
`TestDownloadFailedRetryKeepsUnrelatedHits` (replay refused, pending-row read refused),
`TestDownloadRetryFinishesReplacementCleanup` and `TestDownloadStartupFailureNotRetried`. With the round-2 retry
restored, the read-refused, replacement and startup cases fail (exit 1: `unrelated hit ... err=local_io`; `retried
cleanup ... blocked=false` with the flag left set; `request retried startup recovery: reads=1->3`); all pass with the
fix. `go test ./internal/media -count=1 -timeout 15m`: exit 0, 32.6 s. The full suite and hosted CI are still not run on the fix.

### Hosted CI on `491258b` (2026-12-03)

[Run 47173733036](https://github.com/tiger-seo/whatsapp-mcp/actions/runs/47173733036), push of `491258b`:

| Job | Attempt | Result |
| --- | --- | --- |
| check (gofmt, vet, five builds, govulncheck) | 2 | success |
| test (windows-latest), `go test -timeout 30m ./...` | 2 | success; 12 packages ok, `downloadapi` no tests to run, `sendapi` no test files |
| test (ubuntu-latest), same | 2 | success; same package results |
| test (macos-latest), same | 1, 2 | cancelled: no hosted macOS arm64 runner acquired; nothing ran |
| test (macos-latest), same | 3 | **failure**: `cmd/whatsapp-mcp` failed `TestStdioDiagnosticOrdinaryFailureAndDrop` (failed_sink, full_queue: `ordinary-only exit=1`), `TestMCPPipeNative/all_blocked_stdout` (`missing child event finalizing-true`) and `TestMCPPipeUnix/stderr_closed_ordinary` (`missing child event stdin-entered`); all other packages ok |
| native media cache foundation, Windows / Linux / macOS | 2 | success; 36 / 33 / 32 passed, 2 skipped each |
| real ffmpeg, all three | 2 | success |

Cause of the macOS failure, introduced in `a3202cb`: the new startup warning for a refused `downloads` directory
fired when the directory did not exist but a data-directory ancestor was a symbolic link. The cache open walks with
`O_NOFOLLOW` and fails with `ELOOP` on macOS's `/var -> /private/var`, not with "not exist". With downloads off, the
unexpected warning made the ordinary-diagnostics and pipe tests fail. Linux and Windows temporary paths have no link.

Reproduced in WSL2 Ubuntu with `TMPDIR=/var/tmp/lnk` (a symbolic link to `/var/tmp/real`) at `491258b`:
`go test -count=1 -run 'TestStdioDiagnosticOrdinaryFailureAndDrop|TestMCPPipeUnix' ./cmd/whatsapp-mcp` exit 1 with
the same three messages as macOS. Fix: warn only when `os.Lstat` finds the `downloads` directory itself. With the
fix, the same WSL2 command plus `TestMCPPipeNative` exits 0 (139 s). New case
`TestOpenDownloadsReportsRefusedRoot/missing-under-link` (skipped on Windows, where a symbolic link needs a privilege)
fails in WSL2 without the fix (`rootErr=not a directory log=... download cache directory refused`) and passes with
it. Windows `go test ./internal/media -count=1 -timeout 15m` with TEMP on D: (416 MiB free) exited 1
(`capacity_exceeded`, a lost reservation and denied process kills, all from the full disk); rerun with TEMP on C:
(about 7.5 GiB free) exited 0 in 45.1 s with no failures. Hosted macOS evidence on the fix commit is still needed.

### Hosted CI on `99a28b4` (2026-12-03)

[Run 47189727436](https://github.com/tiger-seo/whatsapp-mcp/actions/runs/47189727436), push of `99a28b4` (code as
of `50cc9ff`). Conclusion of attempt 2: success.

| Job | Attempt | Result |
| --- | --- | --- |
| check (gofmt, vet, five builds, govulncheck) | 1 | success |
| test (windows-latest), `go test -timeout 30m ./...` and verbose follow-ups | 1 | success; all packages ok, 0 failed tests (284 passed, 6 skipped in the verbose steps) |
| test (ubuntu-latest), same | 1 | success; all packages ok, 0 failed tests (347 passed, 7 skipped) |
| test (macos-latest), same | 1 | success; all packages ok, 0 failed tests (348 passed, 6 skipped); the three tests that failed at `491258b` pass |
| native media cache foundation, Windows / Linux | 1 | success; 36 / 33 passed, 2 skipped each |
| native media cache foundation, macOS | 1 | cancelled: no hosted macOS arm64 runner acquired; nothing ran |
| native media cache foundation, macOS | 2 | success; 32 passed, 2 skipped |
| real ffmpeg, all three | 1 | success |

### Third round (2026-12-03)

The review at `9743a9d` returned `BLOCK`: an abort whose cleanup deadline had already passed returned before it set
the retry flag, so on that path fills were again refused until restart. The abort now marks the blocker retryable
before its early return. `TestDownloadAbortPastDeadlineRetried` overruns the cleanup deadline inside the transfer;
without the fix it fails (exit 1: `overrun abort: blocked=true retry=false`), with it it passes (5.7 s). Windows,
TEMP on C:, `CGO_ENABLED=0`: `go test ./internal/media -count=1 -timeout 15m` exit 0, 39.7 s, no failures;
`go vet ./internal/media` exit 0; `gofmt -l internal` printed nothing. Hosted CI on this fix is still to run.

### Hosted CI on `80da9e4` (2026-12-03)

[Run 47195541194](https://github.com/tiger-seo/whatsapp-mcp/actions/runs/47195541194), push of `80da9e4` (code as
of `2200c76`), attempt 1, conclusion success. No job needed a rerun.

| Job | Result |
| --- | --- |
| check (gofmt, vet, five builds, govulncheck) | success |
| test (windows-latest), `go test -timeout 30m ./...` and verbose follow-ups | success; all packages ok, 0 failed tests (284 passed, 6 skipped in the verbose steps) |
| test (ubuntu-latest), same | success; all packages ok, 0 failed tests (347 passed, 7 skipped) |
| test (macos-latest), same | success; all packages ok, 0 failed tests (348 passed, 6 skipped) |
| native media cache foundation, Windows / Linux / macOS | success; 36 / 33 / 32 passed, 2 skipped each |
| real ffmpeg, all three | success |

### Local full suite on `91eba0b` (2026-12-04)

Windows/amd64, Go 1.27.4, `CGO_ENABLED=0`, TEMP on D: (18 GiB free after the run); code as of `2200c76`.
`go test ./... -count=1 -timeout 30m`: exit 0, 12:38:13Z to 12:45:13Z; 12 packages ok (`downloadapi` no tests to
run), `sendapi` no test files. Store 389.979 s, MCP 276.539 s, CLI 274.584 s, WA 182.470 s, media 54.295 s. This is
the first passing local full suite since the code review fixes. [Run 47214262893](https://github.com/tiger-seo/whatsapp-mcp/actions/runs/47214262893),
push of `91eba0b`, concluded success.

### Hosted CI on `f50af74` (2026-12-04), a documentation-only commit

Attempt 1 of push run [47355183659](https://github.com/tiger-seo/whatsapp-mcp/actions/runs/47355183659) failed in
`test (ubuntu-latest)`: `TestMCPIngestPressure` (`cmd/whatsapp-mcp/mcp_pressure_test.go:113`, "next tool did not see
the final ingested message", 0.13 s); every other job passed. The same job passed on the same commit in pull request
run [47355199707](https://github.com/tiger-seo/whatsapp-mcp/actions/runs/47355199707), whose
`real ffmpeg (macos-latest)` job was cancelled because no hosted runner acquired it. The branch does not change that
test. The log does not show the reply, so the cause is not established; a `busy` answer to a call sent right after
the previous reply is one possibility. Failed jobs of both runs were rerun, and attempt 2 of each concluded success,
including `test (ubuntu-latest)` and `real ffmpeg (macos-latest)`.

### Owner's own use on a real account (2026-12-04) and T034 acceptance

The owner ran `stdio` with downloads enabled on their usual data directory, from a build reporting
`v0.1.0-64-g91eba0b-dirty` on Windows 10. Times and download results are from the MCP client's log; header checks are
as the owner's agent reported them and recognition is as the owner reported it. No identifiers are recorded.

| Time (UTC) | Observation |
| --- | --- |
| 13:39:59 | Before downloads were enabled: `download_disabled`. |
| 14:01:08 | A video message dated 2026-11-14: `attachment_unavailable` after about 0.26 s; cause not established. |
| 14:21:33 | Another request: success in 405 ms. The owner's agent reported an MP4 header and about 1.7 MB. |
| 14:36:42 | An image: success in 197 ms. The agent reported a JPEG (JFIF) header and about 111 KB; the owner reports having checked it. |
| 14:40:09 | A voice note: success in 58 ms. The agent reported an Ogg (`OggS`) header and about 29 KB. The owner reports having checked it by playing it in VLC. |
| 14:49:37 | A document: success in 185 ms. The agent reported a PDF 1.7 header and about 23.5 KB. The owner reports having checked it. |

The agent renamed the published video to `.mp4` inside the cache, at the owner's request. The owner finds the `.bin`
name inconvenient. A cache hit, offline reuse and retention were not observed.

**Owner decision (2026-12-04):** the owner confirmed the image, voice note and document, and accepted these departures
from the T034 procedure:

- the usual data directory instead of a new private one under `D:\tmp`;
- no unlinking of the device and no directory deletion, so no cleanup evidence;
- a build marked `dirty` instead of a binary from a named clean commit;
- no record of the planned changes before the run.

Not verified on a real account: pairing a new data directory with this build, the cleanup procedure, offline reuse,
a cache hit and retention. Per-download permission was the owner's own requests to their agent.

## After the merge (2026-12-04)

Pull request #36 was merged as `b0c84f0`; CI on that commit passed. The follow-up change removes the temporary
`media-cache-foundation` job and its two scripts. The cache tests stay in the ordinary `test` jobs. The checks for
denial to another operating-system user and for a real full disk need those fixtures, so they now skip and nothing
in CI repeats them; their evidence above is from the foundation runs.
