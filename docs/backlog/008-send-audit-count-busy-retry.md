# The send audit test counts the records of its own `busy` retries

**Created**: 2026-12-01

**Status**: Closed 2026-12-01; test fixed in `78fb562`.

## Evidence

`TestSendStdioProtocolAuditAndShutdown/info` (`cmd/whatsapp-mcp`) failed on Linux in CI run 46621824299, attempt 1, at
`54dbbd0`: `6 audit events, want 5`. One record was `outcome=not_sent reason=busy`.

## Cause

A send made right after a reply can be refused as `busy`
([a tool call sent right after a reply](007-tool-slot-after-reply.md)). The test makes the call again, each refusal
writes its own audit record as it should, and the test counted every record.

Reproduced on Windows/amd64 on 2026-12-01 in a scratch copy of `50779f7`: a 2 ms delay before the guard freed the
tool credit gave 7 to 11 records in three runs.

## Fix and check

The test now leaves `busy` refusals out of the count of five. With the same delay, 20 runs passed, and a deliberately
duplicated record still failed the test with six. Both checks ran in a scratch copy based on `edf943f`.
