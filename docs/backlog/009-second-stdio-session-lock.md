# A second client session cannot use WhatsApp while the first one runs

**Created**: 2026-12-04

**Status**: Open; follows from the single-owner design. No code changed.

## Evidence

Each `stdio` client starts its own process, and one process owns the data directory. The owner's client logs show
new Claude Code sessions in the same project failing with `reason=lock_held` on 2026-11-30 and 2026-12-01 while an
older session's server held the lock.

On 2026-12-04, after the server's arguments were changed in the client configuration, reconnecting from the same
session failed the same way. The log shows no closing of the old server's input before the new one was started. That
the client treats changed arguments as a new server is an inference, not confirmed.

## Cause

The lock is intended: two processes sharing a session or a database corrupt both. The gap is that there is no way
for a second client to reach the running owner, because `serve` has no MCP endpoint yet. The `lock_held` hint,
"stop the lock holder or use a different data directory", does not say that the holder is usually another client
session, or that killing it leaves the store unsafe and needing offline recovery.

## Options

| Option | Cost |
| --- | --- |
| Say in the hint and in `OPERATIONS.md` to end the other client session, not to kill the process | Small; does not remove the limit. |
| Let clients share one running owner through `serve` | A feature of its own, with its own security decisions. |

## Review trigger

Planning an MCP endpoint for `serve`, another report of `lock_held` from a client, or before the first release.
