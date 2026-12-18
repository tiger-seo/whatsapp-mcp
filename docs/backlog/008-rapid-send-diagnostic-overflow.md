# A burst of refused calls can overflow the diagnostics queue and close the session

**Created**: 2026-12-01

**Status**: Open; a likely cause reproduced. The closing is designed behaviour; whether a burst should reach it is
undecided. No test or code changed.

## Evidence

`TestSendAbuseDisconnectedAndRapid/rapid_repeated_sends` (`internal/mcp`) failed on macOS in CI run 46173855521,
attempt 1, at `0fdb14c` on 2026-11-28: `send_abuse_test.go:404`, `client is closing: EOF` on the first call after a
burst of 60 concurrent sends. Attempt 2 passed on the same commit.
[The feature 008 verification](../../specs/008-send-messages/verification.md) recorded that a slow mandatory
diagnostics queue could explain it, without establishing the cause.

## Cause

Every refused call queues a mandatory diagnostic record. The queue holds 16; one more fails delivery, and the guard
then closes the session, as the stdio contract requires for diagnostics overflow.

Reproduced on Windows/amd64 on 2026-12-01 in a scratch copy of `50779f7`: a 20 ms delay in the test's diagnostics
writer gave the same line and message in three of three runs. That shows the mechanism; the CI log does not show that
it happened there.

A real client that pipelines more calls than standard error drains would lose its session the same way.

## Options

| Option | Cost |
| --- | --- |
| Leave the product; let the test accept a closed session or use a smaller burst (smallest) | The product behaviour stays reachable by a flooding client. |
| Count repeated refusals instead of queuing one record each | Changes the mandatory-record contract; needs the owner's decision. |

## Review trigger

The next failure of this test, a report of a stdio session closing after refused calls, or before the next tagged
release that includes `serve` (the owner accepted the risk for feature 010 on 2026-12-18; over `serve` it stops the
daemon for every session).
