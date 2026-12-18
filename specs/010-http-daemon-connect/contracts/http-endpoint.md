# Contract: MCP HTTP Endpoint of `serve`

MCP Streamable HTTP (stateful sessions, SSE responses), served by `whatsapp-mcp serve` on a loopback address. The
tools, their schemas, results and errors are those of embedded `stdio`; this contract covers only the HTTP layer.

## Address

- `http://<listen>/mcp`, `listen` default `127.0.0.1:8000`, loopback only ([data model](../data-model.md#settings)).
- No TLS. No other path serves anything.

## Checks, in order

Each refusal ends the request. A later check never runs for a refused request; a refused request never reaches the
SDK, a tool, the store or the account.

| # | Check | Refusal |
| --- | --- | --- |
| 1 | Connection slot free (16) | Connection closed at accept, nothing read. |
| 2 | `Host` is `localhost`, `127.x.y.z` or `[::1]`, with the listening port; no `Origin` header | `403`, plain text `forbidden`. |
| 3 | Exactly one `Authorization` header, scheme `Bearer` (case-insensitive), value equal to the token (constant time) | `401`, `WWW-Authenticate: Bearer`, plain text `unauthorized`. |
| 4 | Path is `/mcp` | `404`, plain text `not found`. |
| 5 | Method `POST` or `DELETE` | `405`, `Allow: POST, DELETE` (this includes `GET`: no standalone event stream is offered). |
| 6 | `POST`: `Content-Type: application/json` (parameters such as `charset=utf-8` allowed); `Accept` includes `application/json` and `text/event-stream`; no `Last-Event-ID`; `MCP-Protocol-Version`, if present, is `2024-11-05`, `2025-03-26`, `2025-06-18` or `2025-11-25` | `415` or `400`. |
| 7 | `POST` body: one JSON-RPC message (no batch), valid under the stdio frame rules, at most 64 KiB, or 512 KiB for `tools/call` of `send_message`, `send_file` or `send_audio_message`; read within 15 s | `413` (size) or `400` (shape). A body far over the cap is not read to the end, so a client that keeps uploading may see its connection reset instead of the `413`. |
| 8 | Session: without `Mcp-Session-Id` only `initialize` is accepted and creates a session if fewer than 8 are open; with it, the ID must name an open session and the message must not be `initialize` | `400` (no ID, not `initialize`; or `initialize` with an ID), `503` with `Retry-After: 5` (no session slot), `404` (unknown or closed ID). |
| 9 | A request (a message with an ID): fewer than 12 in flight across all sessions. Notifications and `DELETE` are not counted | `503`, `Retry-After: 1`. |

Refusal bodies are fixed short texts; they never echo a header, the path, the body or the token. A refusal before
authentication (checks 2 and 3) also sets `Connection: close`.

The router reads and checks the body (check 7) before the session and in-flight checks (8 and 9). The 16-connection
limit bounds that memory, at most 16 × 512 KiB. A request in a session that has not finished `initialize` passes to
the session's guard, which answers it as over `stdio` ([research R9](../research.md#r9-one-protocol-handshake-on-every-transport)):
any request other than `initialize` and `ping` gets `-32600` `invalid request`, so a failed `initialize` cannot
lead to an SDK error that stops the process. Such a session cannot be initialized again (check 8); it ends on
`DELETE` or by the idle close.

## Accepted requests

- `POST` with `initialize`: creates the session; the reply carries `Mcp-Session-Id`. Protocol versions are those the
  pinned SDK supports for stateful sessions; an `initialize` that asks for 2026-07-28 is answered with 2025-11-25.
  The 2026-07-28 per-request protocol is not offered: the router's check 6 refuses its version header, so a client
  that tries `server/discover` first gets `400` and falls back to `initialize`. A request whose `_meta` names a
  protocol version is also refused with `400`, by the SDK transport, before the guard.
- `POST` with a request in an open session: passes the session's admission guard, then the SDK. The reply is an SSE
  stream carrying exactly that request's response. Guard and tool refusals (`busy`, invalid parameters, rate limits,
  policy denials) are the same JSON-RPC and tool results as over `stdio`.
- `POST` with a notification or response: `202 Accepted` with no body (the guard accepts only
  `notifications/initialized` once and `notifications/cancelled`, as on `stdio`).
- `DELETE` with an open session's ID: closes it (running calls cancelled), `204`.
- A call the client cancels, and a request it drops before the reply, leave the session open. A reply that cannot be
  delivered is discarded and not redelivered; after a send, the client cannot learn the result from this endpoint.

## Time and size bounds

| Bound | Value |
| --- | --- |
| Header read | 16 KiB, 5 s |
| Body read | 15 s |
| Response write | 2 min 45 s per request |
| Response message | 8 MiB (over: the session is closed) |
| Keep-alive idle | 60 s |
| Session idle | 10 one-minute sweeps without a request (9 to 10 min of running time; a suspend counts as at most one); a request refused with `503` for the in-flight limit still counts as one |

## Session end

A session ends on `DELETE`, idle timeout, a guard failure, or daemon stop. Its ID then answers `404`. Replacing the
token requires stopping `serve` (`token --new` takes the lock), so no session survives a token change.

## Diagnostics

On start: one line with the listen address. Per refusal reason: one summary with a count at most once per 60 s.
Session open and close: one line each, with no session ID. Never: the token, header values, bodies, message content,
client addresses beyond "loopback".
