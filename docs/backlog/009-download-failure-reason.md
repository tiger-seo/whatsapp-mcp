# A failed media download does not say why

**Created**: 2026-12-04

**Status**: Open; proposed after a real-account download failed. No code changed.

## Evidence

On 2026-12-04, with downloads enabled and the session connected, `download_media` for a video message dated
2026-11-14 answered `attachment_unavailable` about 0.26 s after the call. The client's log of the server held only
that error: no HTTP status and no reason. An expired file is the likely explanation, not an established one. A later
request on the same server process succeeded at 14:21:33 UTC, so the application's request checks accept at least
some real answers; the cause of the failure is still unknown.

## Cause

Different failures end in the same code:

- `internal/wa/download.go` returns `attachment_unavailable` for every error it does not classify, including the
  service's 403, 404 and 410 answers, a failed media connection query and transport failures.
- `internal/wa/download_http.go` returns it when the application refuses the request URL or a request header, and
  when the service answers with a redirect.

The library's own warnings do not help: `internal/walog` drops their arguments.

## Proposal

Log one diagnostic for each failed fetch, with a reason from a fixed set and, when the service answered, the numeric
HTTP status. For example: `status` (with the code), `request_refused`, `header_refused`, `redirect_refused`,
`media_connection`, `transport`. Include the number of requests made.

The record must carry no URL, host taken from stored data, direct path, query, key, hash, chat or message ID, file
path or library error text. In `stdio` it goes to stderr only.

Optionally, tell the caller that a 404 or 410 answer means the service no longer has the file, so that a client does
not suggest retrying. This changes the tool's error contract and needs its own decision.

## Tests

On the simulator: one case for each reason, each asserting the record's fields and that none of the synthetic URL,
key, hash or identifier values appears in the diagnostics or on stdout.

## Review trigger

The next unexplained `attachment_unavailable` on a real account, a failed download of a recent attachment during
real-account acceptance, or before the first release.
