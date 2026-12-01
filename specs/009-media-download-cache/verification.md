# Feature 009 Verification

Feasibility evidence, accepted limits and the controls moved to implementation tests are in
[feasibility](feasibility.md#gate-close-out). No implementation exists yet, and no real account has been used.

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
