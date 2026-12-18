# Contract: Commands

Only the changes of this feature. Exit codes: 0 success, 1 failure, 2 usage or invalid configuration, as today.

## `whatsapp-mcp serve`

```text
whatsapp-mcp serve [--listen <host:port>] [--data-dir <dir>] [other existing settings]
```

1. Validates settings. A non-loopback or malformed `listen`, or any `connect` value: exit 2, nothing opened.
2. Takes the data directory lock (`lock_held` as today), opens the store.
3. Loads `<data dir>/http-token`, or creates it when absent. Unsafe or invalid file: exit 1 with the problem and the
   fix (`token --new` for invalid content; the platform's permission command for an unsafe file); the file is not
   changed. The token is never printed.
4. Binds the listen address. Failure (in use, not permitted): exit 1 naming the address, before any WhatsApp
   connection.
5. Checks the send directories, opens the saved session (existing startup and recovery behaviour), registers the
   same tools as `stdio` under the same policies, and serves [the HTTP endpoint](http-endpoint.md).
6. Stops on SIGINT, SIGTERM, Ctrl+C or Ctrl+Break: exit 0 after an orderly stop. Stops with exit 1 after a device
   storage fault, terminal ingest failure, tool store failure, diagnostics failure or SDK internal error.

Logs and diagnostics go to stderr. Nothing is written to stdout.

## `whatsapp-mcp stdio --connect <url>`

```text
whatsapp-mcp stdio --connect http://127.0.0.1:8000/mcp [--data-dir <dir>]
```

- `url`: `http`, host `127.x.y.z`, `[::1]` or `localhost`, path `/mcp`, no credentials, query or fragment. Anything
  else: exit 2, stdout empty.
- Reads the token from `<data dir>/http-token` (same checks as `serve`; absent: exit 1, "no token: start `serve`
  first"). Never takes the lock, opens the store or creates the data directory.
- Relays MCP messages between stdin/stdout and the daemon, unchanged, except that the relay itself answers, and
  does not send: `server/discover` (`-32601`, message `method not found`); a request whose `_meta` names a protocol
  version (`-32602`, `invalid parameters`); a request that arrives while eight are being written (`-32001`,
  retryable); and, until `initialize` has created the daemon session, every message but a valid `initialize`, as a
  new embedded session answers it (`ping`: empty result; invalid parameters: `-32602`; other requests: `-32600`,
  `invalid request`; notifications: dropped). A `503` from the daemon also becomes a `-32001` error for that request.
  A second `initialize` once a session exists ends the relay with exit 1. Requests other than `initialize` are
  written concurrently, so a cancellation, a `ping` or a second call is not held back by a running call. stdout
  carries protocol messages only; diagnostics go to stderr. Input frames: 64 KiB, 512 KiB for a send call; output
  frames 8 MiB.
- After a successful `initialize` the relay sends its own `ping` every 4 minutes (1 minute after a `503`) and keeps the replies off stdout, so
  the daemon does not close the session of a client that is only quiet.
- Settings that only apply to an embedded session (send, download, ffmpeg, retention), when set by flag or
  environment, are named on stderr in one line as not applied; the daemon's own settings decide. Values in
  `config.toml` are the daemon's policy and are not reported.
- stdin EOF, SIGINT, SIGTERM or Ctrl+Break: ends the daemon session (`DELETE`, bounded to 5 s), exit 0. Daemon unreachable, token refused, session lost, redirect,
  over-size response or a non-loopback peer: stderr reason, exit 1. No fallback to an embedded session, no retry.

## `whatsapp-mcp stdio` (embedded, unchanged otherwise)

The protocol is the `initialize` handshake only, up to 2025-11-25 (today 2026-07-28 is also offered):

| Request | Reply |
| --- | --- |
| `server/discover` | `-32601` `method not found` |
| `_meta` names a protocol version, any method | `-32602` `invalid parameters` |
| Before a successful `initialize`: anything but `initialize` and `ping` | `-32600` `invalid request` |

On `lock_held` the message adds: "If `serve` is running, use `stdio --connect http://<listen>/mcp`. Do not kill the
holder: an unclean stop needs offline recovery."

## `whatsapp-mcp token` (new)

```text
whatsapp-mcp token [--data-dir <dir>]          # print
whatsapp-mcp token --new [--data-dir <dir>]    # replace
```

- Print: writes the token and a newline to stdout, nothing else; works while `serve` runs (no lock). Absent: exit 1,
  "no token yet: start `serve` once, or run `token --new`". Unsafe or invalid: exit 1 with the remedy, unchanged.
- `--new`: takes the data directory lock (fails with `lock_held` while `serve` runs: "stop `serve` first"), writes
  a new token, prints it, exit 0. Creates the data directory privately if it is missing. Every client must be given
  the new token; old sessions ended when `serve` stopped. If `http-token` exists, `--new` checks it first: an
  invalid but private regular file is replaced; a link, a file with more than one hard link or a non-private file:
  exit 1 with the same problem and fix as `serve`, nothing changed.

## `whatsapp-mcp status`

Unchanged; it does not print the token or its file path content.
