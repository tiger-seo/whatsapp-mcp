# The offline stdio read test does not retry a `busy` reply

**Created**: 2026-12-01

**Status**: Open; failure reproduced. A test gap over accepted contract behaviour. No test or code changed.

## Evidence

`TestMCPStdioOfflineRead/info` (`cmd/whatsapp-mcp`) failed on Linux in CI run 46178679245, attempt 1, at `90a0af2`
on 2026-11-28: `direct contact result differs from the exact chat read`, where the reply was the `busy` tool error.
Attempt 2 passed on the same commit. It failed the same way on Linux on 2026-12-18 in CI run 50264580387, at
`ea46ac9` (branch `010-http-daemon-connect`, which changes no production or test code of this command).

## Cause

The test calls `get_chat`, sends a ping, then calls `get_direct_chat_by_contact` and compares the two replies byte
for byte. The guard frees the one tool credit only after the first reply's write has returned, and the ping does not
wait for that. This is [a tool call sent right after a reply can be refused as busy](007-tool-slot-after-reply.md).

Reproduced on Windows/amd64 on 2026-12-01 in a scratch copy of `50779f7`: a 100 ms delay in the guard between writing
the `get_chat` reply and freeing the credit gave the same failure in all twelve subtest runs (four log levels, three
runs). The CI log does not record the timing itself.

## Fix

Retry the second call while it answers `busy`, as other native tests and the send harness do.

## Review trigger

The next failure of this test, a change to tool admission, or before the first release.
