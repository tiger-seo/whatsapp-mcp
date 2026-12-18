# Phase 0 Research: HTTP Daemon and Shared Session

Source inspection only, 2026-12-11: `go-sdk` v1.8.0 in the module cache (`mcp/streamable.go`), `internal/mcp`,
`internal/private`, `internal/config` and `cmd/whatsapp-mcp` at `df8715b`. No HTTP code was written or run. The
[plan](plan.md) gates implementation on the feasibility evidence listed there.

## R1. Where the admission guard sits on HTTP

**Decision**: Do not use `sdk.NewStreamableHTTPHandler`. Write a small stateful session router in `internal/mcp`
that, for each new session, creates an exported `sdk.StreamableServerTransport{SessionID: rand.Text()}` and connects
it through the existing `Server.Connect`, so the session gets the same `guardedTransport` as `stdio` (one tool credit
per session, at most four active requests, parameter validation, deadlines, ID rewriting, refusal of server-initiated
messages). Later requests for the session go to that transport's `ServeHTTP`.

**Rationale**: The SDK handler creates its sessions with `connectStreamable`, which calls the SDK server's own
`Connect` with the raw transport (`streamable.go` lines 527–538 and 686). Our guard would never see those sessions,
and `Server.admission` (used by the tool deadlines) would find no guard. AGENTS.md records that SDK middleware is too
late for admission. The guard already wraps any `sdk.Transport`; the streamable server connection delivers each
POST's messages through `Read` and takes responses through `Write` keyed by the client's request ID, which the guard
restores before writing. A busy or invalid reply that the guard writes itself lands on the same POST's stream.

`connectStreamable` also sets two unexported fields (`connection.server`, `connection.toolLookup`). With both nil the
transport falls back to the SDK's standard method table, the SDK's default protocol list for one rejection message,
and skips `Mcp-Param-*` header validation, which none of our tools declares (`streamable.go` lines 1474–1480,
1533–1537, 1618). The unexported `jsonResponse` stays false (responses are SSE) and the transport logger is the SDK's
discard default. These fallbacks are feasibility items F1 and F5, not assumptions.

**Alternatives considered**: The SDK handler plus our own pre-dispatch HTTP middleware can bound bodies, but cannot
attach the per-session guard, so tool credits, deadlines and the "server never sends requests" rule would need a
second implementation. Stateless mode (`Stateless: true`) creates a session per POST, loses `initialize` state and
supports the 2026-07-28 protocol that the guard does not know; rejected. Forking the SDK is a dependency change and
an owner decision; not needed.

R8 adds what the wrapper between the guard and the SDK transport does with a reply that cannot be delivered.

## R2. What the router itself checks, and in what order

**Decision**: Every request passes these checks in order, each refusal ending the request without touching later
stages:

1. Connection slot (accept-time limit; over-limit connections are closed without reading).
2. `Host` names a loopback literal or `localhost` with the listening port; `Origin` is absent. Else 403.
3. `Authorization: Bearer <token>`, constant-time compare. Else 401 with `WWW-Authenticate: Bearer`, no detail.
4. Path is exactly `/mcp`. Else 404.
5. Method: `POST` (JSON-RPC), `DELETE` (end session), `GET` → 405 with `Allow: POST, DELETE`; others 405.
6. `POST`: `Content-Type: application/json`; `Accept` lists `application/json` and `text/event-stream`; no
   `Last-Event-ID`. Body read through a 512 KiB + 1 byte cap, then validated with the existing stdio frame rules
   (`validateFrame`: one JSON-RPC message, no batch, bounded shape); a body over 64 KiB is refused unless it is a
   `tools/call` of a send tool, as on `stdio`. Else 400 or 413.
7. Session: no `Mcp-Session-Id` → only an `initialize` request may create a session (session-table slot, else 503
   with `Retry-After`); with an ID → it must name an open session, else 404 (the MCP client then starts over).
8. For a request (a message with an ID), an in-flight slot across all sessions, else 503. Then the session transport's `ServeHTTP`.

**Rationale**: Host and Origin first, so a browser page cannot even probe the token check (DNS rebinding and
cross-site requests). Authentication before path and method so that nothing but 401 is learned without the token, as
the constitution's "every HTTP request" rule asks. Reusing `validateFrame` keeps one definition of a valid input
across transports. GET 405 is allowed by the MCP transport spec and handled by the SDK client
(`connectStandaloneSSE`); the server never sends unsolicited messages (the guard closes a session that tries), so the
standalone stream would carry nothing and would only be a long-lived connection to bound.

**Alternatives considered**: An `Origin` allow-list setting: no supported client sends `Origin`, and a setting no
one needs is a speculative option (Principle IX). Checking the token after the path: leaks which paths exist.

## R3. Token file and command

**Decision**: The token is 32 bytes from `crypto/rand`, encoded as unpadded base64url with the prefix `wamcp_`
(49 ASCII characters), stored with one trailing newline in `<data dir>/http-token`. `serve` creates it under the
data directory lock when it is missing: a private exclusive temporary file in the data directory
(`private.OpenFile` with `O_CREATE|O_EXCL`, named `http-token.tmp-<random>`), write, sync, then publish with a
no-replace rename to the final name (`renameat2 RENAME_NOREPLACE` on Linux, `renameatx_np RENAME_EXCL` on macOS, a
rename by handle without replacing an existing name on Windows, as `internal/private` already does for the media
cache); an existing entry makes it fail and the temporary file is removed. Under the lock, `serve` and
`token --new` remove leftover temporary names that match the pattern and are private regular files. `token --new`
checks an existing `http-token` first: an invalid but private regular file is replaced by a rename over it; a link,
a file with more than one hard link or a non-private file is refused unchanged with its remedy. Reading uses `private.CheckFile` and `private.OpenFile`, caps the read
at 128 bytes, and accepts only the exact format. A new `token` command prints it (`whatsapp-mcp token`, no lock,
read-only) or replaces it (`whatsapp-mcp token --new`, under the data directory lock, so it fails with `lock_held`
while `serve` runs). The proxy reads the same file.

**Rationale**: 32 bytes meets F04's recommendation. The prefix makes the value recognisable to secret scanners and
in a client configuration. The lock makes replacement imply a restart of `serve`, so "the old token fails on
existing sessions" holds by construction: sessions do not survive the process. The no-replace rename never
replaces an existing entry, never exposes a half-written token and, unlike a hard-link publish, never leaves the
final name with a second link if the process stops between two steps; where the filesystem does not support it, it
fails closed with a clear message. Printing is an explicit separate command, so it can never write into an active stdio
MCP stream (F04).

**Alternatives considered**: A `token` setting (flag/environment/TOML): puts the secret into process listings,
environment dumps or a file that is often shared (F04), and C3 asks for a generated secret. Hot reload of a
replaced token in a running daemon: needs session revalidation for no user benefit, since rotation is rare. Printing
the token from `serve` at startup: mixes the secret into logs.

## R4. Bounds

**Decision**: Fixed values from the plan's [budget table](plan.md#resource-budgets), approved by the owner on
2026-12-18: 128 open
connections, 16 KiB of request headers, 5 s to read headers, 15 s to read a body, 64 KiB / 512 KiB bodies (as
`stdio` frames), 8 MiB per response message (the stdio output bound, checked before encoding), a write timeout of
2 min 45 s (the 15 s body read, the send deadline of 2 min 15 s and 15 s margin: Go's write timeout starts when the request headers have been read), 60 s keep-alive idle, 8 open sessions, 10 min session
idle, 12 requests in flight across all sessions. Unauthenticated and otherwise refused requests are counted per
reason and reported at most once per minute.

**Rationale**: The write timeout must not cut a send reply that the tool contract allows; all other tools finish in
10 s (65 s for downloads). Eight sessions covers several desktop assistants plus n8n workflows; each session already
has one tool credit, so at most eight tool calls run at once, and the store's own admission still bounds reads. The
idle timeout reclaims sessions whose client vanished without `DELETE`. It counts one-minute sweeps, not wall time:
a sweep adds one to each session with no request in flight and the tenth closes it. Any authenticated request that
names the session resets the count, one refused with `503` at the in-flight check included, so a busy daemon does not
expire a live session; so time a machine is suspended counts as at most one minute and waking it does not expire a live relay's
session (not verified on a real suspend). The in-flight limit is below the connection limit, or it could never
be reached: each HTTP/1.1 connection carries one request at a time. It counts requests only, so that a cancellation
is never refused.

The connection limit must not be reachable by the daemon's own relays at their designed load, because a connection
closed at accept ends a relay (design review round 5: with 16, the idle keep-alive connections of about eight relays
filled it). A relay needs at most 10 connections at once (8 request writes, its ping, and one for `initialize`, a
notification or `DELETE`, which the reading goroutine sends one at a time), so it caps its transport at 10, keeps at
most 2 idle and closes them after 30 s. Eight sessions then use at most 80 of 128. The limit bounds body memory at
128 × 512 KiB, which only a token holder can send, because the token is checked before the body is read. A direct
HTTP client with the token chooses its own connection count, is not held to the cap and can take the other slots
(accepted, [R7](#r7-residual-risks-to-record)). Per-request refusal logs would let any local process fill the log; a
per-minute summary keeps the evidence.

**Alternatives considered**: Settings for these values: no current need (Principle IX). No write timeout: violates
M10. A per-request timeout shorter than the send deadline: cuts legitimate sends and invites a duplicate send.

## R5. `stdio --connect` relay

**Decision**: A message relay in `internal/mcp`, not an MCP client session. The stdin/stdout side is the existing
`framedTransport` (same 64 KiB / 512 KiB input and 8 MiB output bounds and validation as embedded `stdio`); the
daemon side is `sdk.StreamableClientTransport` with `MaxRetries: -1` (no retries), `DisableStandaloneSSE: true`, an
`http.Client` whose transport has no proxy, dials only loopback (checks the connected peer address), sets
`Authorization` on every request, caps each response body at 8 MiB + 64 KiB and each SSE event at the same size
(`MaxEventSize`), and whose `CheckRedirect` refuses every redirect. Messages are copied unchanged in both directions,
with these exceptions found by feasibility F4 and the design review of 2026-12-17:

- Each request is written on its own goroutine (at most eight), notifications in order on the reading goroutine. The
  SDK client's `Write` blocks until the reply headers arrive, which for a tool call is the reply, so a relay that
  wrote one message at a time would hold back a `notifications/cancelled`, a `ping`, a second call (which should get
  `busy`) and a stdin EOF until the call ended.
- A `503` is a retryable error for that request (`-32001`), not the end of the relay; the SDK treats it as transient.
  The router never refuses a notification for the in-flight limit, so there is none without a request to answer.
- `server/discover` is answered by the relay with `-32601` (`method not found`, as embedded `stdio`, R9) and not
  sent, so a client that opens with it falls back to `initialize`. A request whose `_meta` names a protocol version is
  likewise answered `-32602` `invalid parameters` and not sent (the HTTP transport would answer `400`).
- **No daemon session yet** (until an `initialize` POST returns a session ID): the relay classifies each message as
  a fresh guard would, with the guard's own parameter check, and sends only a valid `initialize`. Of the other
  requests, `ping` gets an empty result, invalid parameters `-32602` and the rest `-32600` `invalid request`
  (the router would answer `400`). Notifications are dropped; embedded `stdio` closes its session on an early
  `notifications/initialized`, the relay does not. A `503` to `initialize` creates no session, so the client may
  send it again. `initialize` is written on the reading goroutine, as notifications are, so later messages wait
  for the session ID.
- **With a daemon session**, a second `initialize` ends the relay (the router answers `400`), as it closes an
  embedded session.
- **Keepalive.** After the daemon has answered `initialize` with a result, the relay sends its own `ping` every
  4 minutes. Its ID is `relay-ping-` plus `rand.Text()`, so it cannot collide with a client's ID (the guard closes a
  session on a duplicate). At most one is outstanding; its reply, an error such as `busy` included, is not written
  to stdout. It does not take one of the eight write slots. After a `503` the next ping follows in 1 minute. The relay's
  HTTP transport closes an idle connection after 30 s, before the daemon's 60 s, so it does not reuse a connection the
  daemon is closing. It opens at most 10 connections and keeps at most 2 idle (R4). Stdin EOF with a ping outstanding still exits 0. Any other failure of a ping ends the relay, so a stopped daemon is reported without
  waiting for the next call. Without the ping, a desktop assistant that paused for 10 minutes would lose the server:
  its next call would get `404`, the relay would exit, and a stdio client need not start it again (design review
  round 3).
- A request that arrives while eight are being written is answered by the relay with the retryable `-32001`
  error. The relay never stops reading stdin, so a cancellation behind it is not held back. The daemon's guard
  holds at most four requests of a session and answers the others at once, so this is not reached in normal use.
- A response whose error is not a wire error is the SDK client's local answer to a request that ended without a reply
  (daemon stopped, stream cut); the relay passes it on and ends with exit 1.
- Both response bounds are set: the body cap stops an over-size JSON reply, `MaxEventSize` an over-size SSE reply.

The daemon's session ID is captured by the SDK client connection from the `initialize` response. On stdin EOF,
SIGINT, SIGTERM or Ctrl+Break the relay closes the client connection (5 s bound), which sends `DELETE`, and exits 0;
without it a killed relay, which also stops pinging, would hold one of the 8 session slots until the idle close. Any other HTTP failure
ends the relay with a stderr reason and exit 1; there is no fallback and no reconnect.

**Rationale**: The client and the daemon negotiate `initialize` directly, so the proxy's only protocol state is
whether a session exists and was initialized, and tools behave exactly as over HTTP. The SDK client transport handles SSE parsing and session headers; without an SDK
client session it never opens the standalone stream (`sessionUpdated` is not called). Checking the peer address
after dialling (not only the URL) refuses a `localhost` that resolves elsewhere. Env proxies (`HTTP_PROXY`) would
otherwise route a loopback request elsewhere in some configurations; disabling them removes the question.

**Alternatives considered**: A raw byte relay of HTTP requests: would reimplement SSE framing and session
headers. An SDK `Client` plus a local `Server` that forwards each tool: duplicates every schema and breaks with any
new tool.

## R6. `serve` lifecycle

**Decision**: `serve` uses the same wiring as `stdio` (one function builds the tool server: read tools, send service
with `prepareSending`, download service), the same diagnostics on stderr, the same tool-store and device-fault
signals. Order at startup: settings → lock → store → token (create or load) → bind the listener → owner (WhatsApp)
→ tools → serve HTTP. At stop: close the listener, end every session (cancelling running calls through the session
context), wait for HTTP handlers within 5 s, then the existing owner and store stop order; the lock is released last
as today.

**Rationale**: FR-002 requires no connection attempt when the address or token fails. Sharing the wiring keeps one
definition of the tools and policies for both transports (FR-007). Store and owner leases already retain accounting
through actual return, so a handler that outlives the 5 s wait cannot release the lock early.

**Alternatives considered**: Starting HTTP before the owner so reads work during connection: the owner attach is
bounded and reads do not need it, but the bind must still precede the connect; this order gives both.

## R7. Residual risks to record

The owner accepted these on 2026-12-18; the clients not tried stay unverified.

- **Connection exhaustion** (design review round 4): a local process without the token can open all 128 connections
  and reopen each one as the 5 s header timeout closes it. New connections are then closed at accept, so requests
  fail, and a `--connect` relay, a quiet one included because its ping needs a new connection, exits 1 and stays
  down until its client starts it again. A client with the token can do the same (design review round 6): it is not
  held to the relay cap, and a connection it neither reuses nor closes stays for the 60 s idle time, so about two new
  ones a second keep all 128 taken. No data or account access. Not taken: dropping the oldest unauthenticated
  connection instead of the new one ([backlog](../../docs/backlog/010-connection-exhaustion.md)).
- **Port squatting**: another local process that binds `127.0.0.1:8000` before `serve` makes `serve` fail at startup
  (the owner sees it), but a `--connect` proxy started meanwhile would send it the token. Loopback TCP gives no
  portable way to check the listening process. Mitigations considered: a proof-of-token handshake before the proxy
  sends the token (a non-standard pre-authentication exchange, against "every request needs the token"), or
  per-platform owner-PID lookup of the listening socket (Windows `GetExtendedTcpTable`, Linux `/proc/net/tcp`, no
  equivalent without privileges on macOS). Neither is proposed; the operator guide states the risk, and `token --new`
  is the remedy after a suspected leak.
- **Token holder powers**: by the 2026-12-11 decision a token holder is the owner's client; a prompt-injected or
  compromised client can do what the policies allow (F01 residual, as for `stdio`).
- **Diagnostics flood by an authenticated client**: guard denials are audited per event, and a burst can overflow the
  16-record mandatory diagnostics queue; a failed delivery latches `Diagnostics.failed`, closes the session and wakes
  `runShell`, which stops the process (`docs/backlog/008-rapid-send-diagnostic-overflow.md`,
  `internal/mcp/diagnostics.go` `failLocked`). With several sessions this stops the daemon for all clients.
  This feature does not change that behaviour; the backlog item is revisited before the next tagged release that
  includes `serve` (owner, 2026-12-18), and this plan adds `serve` to its scope.
- **SDK internal error latch**: as in `stdio`, an SDK internal error stops the process (exit 1), and over HTTP it ends
  every session. Only authenticated traffic reaches the SDK. Feasibility F5 (2026-12-17) found: none of 47 single
  authenticated inputs fires it, because the guard answers every duplicate, out-of-order or malformed message
  itself; but a sequence does. An `initialize` that the guard rejects itself (no `clientInfo`, array `params`, a
  numeric `protocolVersion`) still gets a session ID from the SDK transport, and the next `tools/list` or
  `tools/call` in that session reaches the SDK before any `initialize` and logs "method invalid during
  initialization" at error level (found by the design review; the same path exists over `stdio`).
  A second path is per-request metadata: over the guarded transport that `stdio` uses, `ping`, `initialize` and
  `logging/setLevel` whose `_meta` names the 2026-07-28 protocol fire the latch today (over HTTP the transport
  answers `400` first). **R9 closes both** (T037). The list of inputs is still not exhaustive, and without the guard
  a duplicate `notifications/initialized` fires the latch.
- **Bad `initialize` requests keep a session slot**: an `initialize` with array parameters, a numeric `protocolVersion`
  or no `clientInfo` is answered `200` with a session that stays open until the 10 minute idle close, so a token
  holder can occupy the 8 slots. Such a session cannot be initialized again, because the router refuses an
  `initialize` with a session ID. Accepted as part of token-holder powers; the idle close reclaims them.
- **Diagnostics records**: HTTP session open and close lines are ordinary (droppable) records, not mandatory ones, so
  a session-churn loop cannot fill the 16-record mandatory queue. Guard denials and tool error results are
  mandatory records today; see the diagnostics flood bullet above and the owner decision recorded in
  [verification.md](verification.md#owner-decisions).
- **Port 8000 is also FastMCP's default**: another local MCP server on 8000 while `serve` is down would receive the
  token from `stdio --connect` (the squatting risk above); the operator guide says so.
- **Clients not tried**: whether n8n's MCP client sends `DELETE` on close (an unclosed session holds a slot for 10
  minutes), its request timeout (a send longer than it is cancelled or its reply lost, R8), and whether Electron-based
  clients send `Origin` (refused with `403`) are not verified; they need a real client and are listed for the owner.

## R8. Replies that cannot be delivered

Added 2026-12-12 after gate F1 failed ([feasibility](feasibility.md#f1-session-router-failed)); approved by the owner
the same day.

**Decision**: The wrapper between the session's guard and its SDK transport checks the reply's size first. An
over-size or unencodable reply returns an error, so the guard closes the session. An error from the SDK transport's
own `Write` is reported to the guard as success: the reply is discarded, the request's credit is released and the
session stays open. `guardedConnection` and `stdio` do not change.

**Rationale**: Over HTTP each reply belongs to one POST. When the client cancels or drops that POST, the transport
returns `stream not connected or already closed`, and the guard treats any write error as fatal. The SDK client
cancels by closing the POST, so an ordinary cancellation ended the session. Over `stdio` the same reply is written to
the pipe and the session continues.

**Consequences**: A discarded reply is never redelivered, including a send result: the client cannot tell from the
session whether the message went. A reader whose receive buffer fills blocks the reply write; the guard ends that session at the tool deadline, and the
slot is freed when the write returns (at the write timeout, or at stop). The SDK's error values are in an internal package, so the wrapper cannot single out the undelivered case;
the other known causes are a session that is already closing.

**Alternatives considered**: Changing `guardedConnection` to tolerate write errors: weakens `stdio`, where a failed
write means the pipe is broken. Matching the error text: breaks silently with a pin change. An `EventStore` so that
replies can be replayed: adds retained message data and resumption, which the feature does not offer.

## R9. One protocol handshake on every transport

Added 2026-12-18 after design review round 2.

**Decision**: The guard serves only the `initialize` lifecycle, on every transport. For each request (a message
with an ID), in this order:

1. `server/discover`: `-32601` `method not found`, with no diagnostic record, because a current client probes with
   it on every connection.
2. A `_meta` with the key `io.modelcontextprotocol/protocolVersion`, whatever its value, on any method; or
   parameters that are invalid as today: `-32602` `invalid parameters`.
3. Any method but `initialize` and `ping` before an `initialize` has succeeded: `-32600` `invalid request`.
4. The existing unsupported-method and `busy` answers.

"Succeeded" means the guard has forwarded a valid `initialize` to the SDK (the existing `initialized` flag, set
when the request is read); the SDK handles `initialize` before it reads the next message, so a client that sends
its next message right after the reply cannot race it. A refused `initialize` does not set the flag, so over
`stdio` a later valid one is accepted; a second one after success still closes the session. Notifications are not
answered and behave as today: `notifications/initialized` before `initialize` closes the session.

**Rationale**: The SDK decides the lifecycle per request from that one `_meta` key and reports a misuse as an
internal error, which stops the process. Refusing the key removes the class instead of listing inputs, and the
other `io.modelcontextprotocol/` keys have no effect without it. HTTP sessions cannot use 2026-07-28 anyway (the
transport is stateful), so offering it on `stdio` alone would give the transports different behaviour.
A prototype of this rule in a scratch worktree (2026-12-18, not committed) gave no latch in any
failed-initialize or per-request-metadata row of F5.

**Consequences**: Embedded `stdio` stops offering 2026-07-28: a current go-sdk client gets `method not found` for
`server/discover` and falls back to 2025-11-25. `Subscribe` from such a client now returns `method not found`;
under 2026-07-28 it returned no error.

**Alternatives considered**: Stripping the key and serving the request: the client would believe it speaks
2026-07-28 while the server answers 2025-11-25. Refusing only the inputs known to fire: leaves the next SDK
method unchecked. Keeping 2026-07-28 on `stdio`: needs its own lifecycle rules in the guard for one transport.
