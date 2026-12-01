# Feature 009 Verification

Feasibility evidence, accepted limits and the controls moved to implementation tests are in
[feasibility](feasibility.md#gate-close-out). The foundation is partially implemented; no real account has been used.

## Owner reviews

| Stage | Date | Commit | Verdict | Owner decision |
| --- | --- | --- | --- | --- |
| design | 2026-12-01 | 73cb836 | PASS | |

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
