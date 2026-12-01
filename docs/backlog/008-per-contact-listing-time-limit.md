# The per-contact memory test fails on a 50 ms wall-clock limit in ordinary CI

**Created**: 2026-12-01

**Status**: Open; cause of the slow run not identified. No test or code changed.

## Evidence

`TestPerContactMemory/even` (`internal/store`) failed on macOS in CI run 46173855521, attempt 1, at `0fdb14c` on
2026-11-28: `LastInteraction used 93592 B in 86.460125ms, want below 1 MB and 50 ms`. Memory was within bounds.
Attempt 2 passed on the same commit.

This is the same assertion as [the heavy store test limit](003-heavy-test-wall-clock-limit.md), which recorded it in
the opt-in heavy run. The test is skipped only with `-short`, so the ordinary three-platform CI run exposes it too.

## Follow-up

Handle both items together: measure the spread on the hosted runners, then replace the fixed limit with a bound that
still catches a real slowdown. Keep the memory assertions unchanged.

## Review trigger

The next failure of this test, or before a release.
