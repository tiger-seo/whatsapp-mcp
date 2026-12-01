# The real write-ahead log drain test races the reader's 5-second deadline

**Created**: 2026-12-01

**Status**: Open; cause reproduced. A test race, no product defect found. No test or code changed.

## Evidence

`TestToolMessageLifecycleActualWALDrain` (`internal/store`, feature 007) failed on Windows in CI run 46558131248,
attempt 1, at `50779f7` (job `test (windows-latest)`, step "Native message tool acceptance"):
`WAL did not cross drain limit: 67108864`, after 6.58 s. Attempt 2 passed; the same test took 1.54 s and the log
reached 135,725,192 bytes.

## Cause

The test holds a message read open in its callback, then writes up to twenty 8 MiB rows and expects the write-ahead
log to pass 128 MiB. A tool read has a 5-second deadline (`enterToolLocked`, `internal/store/admit.go`). The read
runs in a `database/sql` transaction bound to that context, so when the deadline passes, `database/sql` rolls the
transaction back even though the callback has not returned. The snapshot is gone, later commits can reset the log, and
`journal_size_limit` cuts it to 64 MiB, which is the reported number.

Reproduced on Windows/amd64 on 2026-12-01 in a scratch copy of `50779f7`: a 5.5 s sleep before the thirteenth insert
gave the identical message and size in three of three runs. A sleep before the first insert failed too, at 8,903,352
bytes. Without the sleep the test passed.

The tool place stays reserved until the callback returns, and a released snapshot cannot make the log grow, so the
bound the test protects is not breached. The helper `toolWALActualWritesCancelSnapshot` in `tool_reader_test.go`
already notes that on a slow runner the 5-second timer can fire first.

## Options

| Option | Cost |
| --- | --- |
| Lengthen the reader's deadline for this test through a test hook (preferred) | A small test-only seam in the store. |
| Make the writes faster (fewer, larger rows, or relaxed synchronisation on the test writer) | Narrows the window without closing it. |
| Skip the run when the reader's context has already expired | A slow runner then proves nothing. |

## Review trigger

The next failure of this test, a change to the tool read deadline or the write-ahead log guard, or before the first
release.
