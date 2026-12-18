# Data Model: HTTP Daemon and Shared Session

No database schema change. The feature adds one private file, two settings, and in-memory session state.

## Access token (file `<data dir>/http-token`)

| Field | Rule |
| --- | --- |
| Value | `wamcp_` + unpadded base64url of 32 bytes from `crypto/rand` (49 ASCII characters). |
| File content | The value plus one `\n`; nothing else. Read at most 128 bytes; any other content is invalid. |
| Protection | Private regular file through `internal/private` (owner-only on Unix; user, SYSTEM and Administrators on Windows); no link, no second hard link. |

**States and transitions**

```text
absent ──serve (under lock)──▶ present ──token --new (under lock)──▶ present (new value)
present + unsafe/invalid ──serve / token / --connect──▶ refused, unchanged (message names the remedy)
```

- Created only by `serve` (when absent) and replaced only by `token --new`, both holding the data directory lock:
  private exclusive temporary file (`http-token.tmp-<random>`), write, sync, then no-replace rename to the final
  name (create) or rename over it (replace); the temporary name is removed in every outcome. Leftover temporary
  names from a stopped process are removed under the lock when they are private regular files.
- `token --new` replaces an invalid but private regular file; it refuses a link, a file with more than one hard
  link or a non-private file unchanged, with the remedy.
- Read by `serve` (once, at startup), `token` (print) and `stdio --connect` (once, at start), none of which changes
  it.
- A running `serve` keeps the value it read; a replacement takes effect at the next `serve` start, which also ends
  every session opened with the old value.

## Settings

| Setting | Flag / environment / `config.toml` | Default | Validation |
| --- | --- | --- | --- |
| `listen` | `--listen` / `WHATSAPP_MCP_LISTEN` / `listen` | `127.0.0.1:8000` | `host:port`; host is an IPv4 loopback literal (127.0.0.0/8), `::1` in brackets, or `localhost` (bound as `127.0.0.1`, never resolved); port 1–65535. Anything else fails at startup. Used by `serve` only. |
| `connect` | `--connect` / `WHATSAPP_MCP_CONNECT` / not allowed in the file | empty (embedded) | Absolute `http` URL, host a loopback literal or `localhost`, explicit or default port, path exactly `/mcp`, no user info, query or fragment. Used by `stdio` only; set for any other command it fails at startup. |

`connect` is not a file key so that a shared `config.toml` cannot turn every `stdio` start into a proxy. The help
text of `media_download_enabled` changes from "embedded stdio" to "stdio and serve".

## HTTP session (in memory, daemon only)

| Field | Rule |
| --- | --- |
| ID | `crypto/rand.Text()` (26 characters); sent in `Mcp-Session-Id` on the `initialize` reply; never logged. |
| Transport | One `StreamableServerTransport` connected through `Server.Connect`, so it has its own admission guard. |
| Idle count | One-minute sweeps since the latest authenticated request naming the session, a `503` one included; at 10 it closes. |
| In flight | Count of this session's requests inside the SDK; a session is not idle while it is above zero. |

**States**

```text
(initialize POST, slot free) ──▶ open ──DELETE / idle 10 sweeps / guard failure / daemon stop──▶ closed (ID removed, 404)
```

At most 8 open sessions. A session never outlives the process, the token value it was opened with, or the owner.

## Refusal counters (in memory, daemon only)

One counter per reason: `host_origin`, `unauthenticated`, `not_found`, `method`, `body`, `session`, `capacity`.
Each is reported as one summary line with its count at most once per 60 s, and reset when reported. No client value
(token, header, path, body, address) is kept.

## Proxy (process, `stdio --connect`)

Holds the URL, the token value read once, the daemon's session ID (kept by the SDK client connection) and two
connections: the stdio framing and the HTTP client. Owns no file, lock, store or account state.
