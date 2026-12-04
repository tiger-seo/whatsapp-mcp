# The ingest pressure test failed once on Linux

**Created**: 2026-12-04

**Status**: Open; failed once, not reproduced. No test or code changed.

## Evidence

`TestMCPIngestPressure` (`cmd/whatsapp-mcp/mcp_pressure_test.go`, feature 006) failed in CI run 47355183659,
attempt 1, job `test (ubuntu-latest)`, at `f50af74`: `next tool did not see the final ingested message`, after
0.13 s. The same job passed on the same commit in run 47355199707, and attempt 2 of the failed run passed. The
commit changed documentation only.

## Cause

Not established: the failure message does not include the reply. One likely explanation, from reading the test, is
that the last `get_chat` call is sent right after the previous reply and is refused as `busy` before the tool slot
is free, which is the behaviour in [007-tool-slot-after-reply.md](007-tool-slot-after-reply.md).

## Options

| Option | Cost |
| --- | --- |
| Print the reply in the failure message (do first) | None; the next failure shows the cause. |
| Retry the last call while the reply is `busy` | A small test change, justified only once the cause is confirmed. |

## Review trigger

The next failure of this test, a change to tool admission, or before the first release.
