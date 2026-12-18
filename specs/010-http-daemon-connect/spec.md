# Feature Specification: HTTP Daemon and Shared Session

**Feature Branch**: `010-http-daemon-connect`

**Created**: 2026-12-11

**Status**: Draft

**Input**: [Roadmap item 010](../../docs/roadmap.md#010-http-daemon-serve-and-stdio---connect): Serve the same MCP tools over Streamable HTTP at `/mcp` on `127.0.0.1:8000` behind a generated bearer token. Also let `stdio --connect` proxy to a running daemon.

**Source requirements**: [Project specification](../../docs/specification.md) G3, A2/A3, M2, C1–C4, D1 (`--connect`), D15, D17, the HTTP timeouts and shutdown rules in M10, and the access decisions in §8.11. Avoid the historical defect in §4.2 (an HTTP endpoint without authentication, served on every path). Backlog items taken up: [`009-second-stdio-session-lock`](../../docs/backlog/009-second-stdio-session-lock.md) (a second client cannot reach the running owner) and [`005-device-fault-command-wait`](../../docs/backlog/005-device-fault-command-wait.md) (`serve` keeps waiting after a device storage fault), whose review triggers this feature meets.

## Clarifications

### Session 2026-12-11

- Q: Which tools and access policy apply to HTTP and `--connect` clients (F01)? → A: The same as embedded `stdio`: all twelve tools under the existing read, send and download policies; no HTTP-specific opt-in. Recorded in §8.11.
- Q: May `serve` listen on a non-loopback address, and may `--connect` reach a remote URL (F02)? → A: No. Loopback only for both; remote transport waits for a later decision. Recorded in §8.11.

## User Scenarios & Testing *(mandatory)*

### User Story 1 - Run one long-lived WhatsApp service for network clients (Priority: P1)

The owner starts `whatsapp-mcp serve` once. It opens the saved WhatsApp session and offers the MCP tools at one local web address. An automation tool such as n8n, or any MCP client that speaks Streamable HTTP, connects to that address with the owner's token and uses the tools while the service keeps running.

**Why this priority**: Without it, only a client that starts its own `stdio` process can use the tools, and only one such process can own the account at a time.

**Independent Test**: Start `serve` on a seeded data directory with a fake account connection. Connect a standard MCP HTTP client with the token, list the tools and call each read tool. Compare the results with the same calls over `stdio`.

**Acceptance Scenarios**:

1. **Given** a data directory with no token yet, **When** the owner starts `serve` with default settings, **Then** the service creates a private token file, listens only on `127.0.0.1:8000` and serves MCP only at `/mcp`.
2. **Given** a running service, **When** a client sends a valid MCP request to `/mcp` with `Authorization: Bearer <token>`, **Then** it can open a session, list the tools and call them, with the same parameters, results and errors as over `stdio`.
3. **Given** a running service, **When** a request has no token, a wrong token, a malformed authorization header or a token for a different scheme, on any path and any method, **Then** it is refused as unauthenticated before any session is created or resumed, any tool runs or any stored data is read.
4. **Given** a running service, **When** an authenticated request is for any path other than `/mcp`, **Then** it is answered "not found" and reaches no tool.
5. **Given** a running service, **When** the owner presses Ctrl+C or sends SIGTERM, **Then** the service stops accepting requests, ends open sessions, finishes or cancels running tool calls within their bounds, and then stops the account connection with the existing quiet-stop order before releasing the data directory.

### User Story 2 - Share the running service with a desktop assistant (Priority: P2)

The owner already runs `serve`. They configure Claude Desktop (or another stdio-only client) with `whatsapp-mcp stdio --connect <url>`. The assistant then works through the running service instead of failing with `lock_held`, so the desktop assistant and n8n use one WhatsApp session.

**Why this priority**: It removes the "second client is locked out" limit in the backlog, but it depends on Story 1.

**Independent Test**: Start `serve` on a seeded data directory. Run `stdio --connect` against it from a test harness that speaks MCP over stdio. Call every tool and compare the results with direct HTTP calls. Run a second `--connect` session at the same time.

**Acceptance Scenarios**:

1. **Given** a running service, **When** the owner starts `stdio --connect http://127.0.0.1:8000/mcp`, **Then** the proxy obtains the token without it appearing on the command line, does not open or lock the data directory's database, and relays MCP traffic both ways so that tools behave as over a direct connection.
2. **Given** two `--connect` sessions and one HTTP client, **When** they call tools at the same time, **Then** every call is either served or refused with the existing retryable `busy` answer; no call fails with `lock_held`.
3. **Given** no service at the URL, a refused token, or a URL that is not an allowed `--connect` target, **When** the proxy starts, **Then** it prints a clear error on stderr, writes nothing to stdout, exits with a non-zero code, and does not fall back to opening the data directory itself.
4. **Given** an active proxy session, **When** the service stops or the network connection ends, **Then** the proxy reports it on stderr, ends the stdio session and exits non-zero, without writing anything but protocol messages to stdout.

### User Story 3 - Know and control the token (Priority: P3)

The owner can print the token to configure a client, and can replace it when it may have leaked.

**Why this priority**: The token is the only credential for the service; the owner must be able to give it to their own clients and revoke it.

**Independent Test**: Create a token, print it with the documented command, replace it, and show that the old token no longer works on new and existing sessions.

**Acceptance Scenarios**:

1. **Given** a data directory with a token, **When** the owner runs the documented print command, **Then** the token is written to that command's own stdout only, whether or not `serve` is running, and nothing else changes.
2. **Given** a data directory without a token, **When** the owner runs the print command, **Then** it says that no token exists yet and how to create one, and it creates nothing.
3. **Given** the owner replaces the token by the documented procedure, **When** a client uses the old token on a new request or an existing session, **Then** the request is refused as unauthenticated.
4. **Given** an existing token file that is not private, is a link, or has invalid content, **When** `serve` or the print command starts, **Then** it refuses with a message that names the problem and the command that fixes it, and does not overwrite, follow or change the file.

### Edge Cases

- The listen address is already in use, cannot be parsed, or names a host that is not an address: `serve` fails at startup with a clear message before it connects to WhatsApp or changes the account state.
- `--listen` names a non-loopback address (for example `0.0.0.0`, a LAN address or a host name that resolves to one): `serve` refuses it at startup and says that only loopback is supported (§8.11, 2026-12-11). `localhost` is accepted and `serve` binds it as `127.0.0.1` without resolving it; any other host name is refused. `--connect` checks the address it actually connected to and refuses a non-loopback one.
- A request carries an `Origin` header (a web page in a browser) or a `Host` header that does not name the listening address: it is refused before authentication succeeds or fails, so a web page cannot use the owner's local service, including through DNS rebinding.
- A request body larger than the limit for its tool, a slow client that sends a body or reads a reply very slowly, many open connections, or many idle sessions: each is cut off at a fixed bound without affecting other sessions' valid calls. One case is accepted otherwise: a local process, with or without the token, that keeps every connection slot taken denies service to all clients until it stops.
- A client uses a session ID it did not receive, or a session ID after the session ended or the service restarted: the request is refused; the session ID never replaces the token.
- `stdio` without `--connect` while `serve` holds the data directory: it still fails with `lock_held`, and the message now says that `--connect` reaches the running service.
- `--connect` and settings that only apply to an embedded session (for example send or download settings) are given together by flag or environment: the proxy does not apply them, because the service enforces its own policy; it says so instead of ignoring them silently.
- A device storage fault or an ingest failure while `serve` runs: the service stops normally and exits 1, like `stdio`, instead of staying up with no usable account.
- The WhatsApp session is not paired or not connected: read tools that work offline over `stdio` work the same over HTTP; `serve` never starts pairing or recovery on a client's behalf.

## Requirements *(mandatory)*

### Functional Requirements

- **FR-001**: `serve` MUST offer MCP Streamable HTTP at the path `/mcp` only. The listen address MUST default to `127.0.0.1:8000` and be settable with `--listen`, `WHATSAPP_MCP_LISTEN` and `listen` in `config.toml`, with the existing precedence. An invalid address, or one that is not a loopback address, MUST fail at startup with a clear message (§8.11, 2026-12-11: loopback only).
- **FR-002**: `serve` MUST validate its settings, prepare the token and bind the listen address before it opens the WhatsApp connection. A failure in any of these MUST stop the command without a connection attempt.
- **FR-003**: Every HTTP request, on every path and with every method (including the requests that create, resume, stream and end an MCP session), MUST carry `Authorization: Bearer <token>`. The token MUST be compared in constant time. A request without a valid token MUST be refused as unauthenticated before any session, tool, store or account work, and the refusal MUST NOT reveal anything about the token. A session ID MUST NOT replace the token.
- **FR-004**: The token MUST be generated on the first `serve` run when it is absent, from the operating system's cryptographic random source with at least 32 random bytes. It MUST be stored in the data directory through the existing private-file rules (owner-only on Unix; the user, SYSTEM and Administrators on Windows), created atomically without following or overwriting an existing entry. An existing token file that is not private, is a link, or does not hold a valid token MUST be refused with the corrective command; it MUST NOT be repaired silently.
- **FR-005**: The token MUST NOT appear in logs at any level, error messages, help, status output, diagnostics or the MCP protocol stream. An explicit owner command MUST print it to that command's stdout. A documented procedure MUST replace the token; after replacement the old token MUST fail on new requests and on sessions opened with it.
- **FR-006**: A client holding the token, over HTTP or through `--connect`, MUST get the same twelve tools as the embedded `stdio` client, under the same owner policies: reads of all stored chats and contacts, sends only under `send_allowed_recipients` and its rate limits, downloads only when `media_download_enabled` is set (§8.11, 2026-12-11). No HTTP-specific opt-in is added, and the policies are those of the daemon's own configuration.
- **FR-007**: Whatever tools FR-006 allows MUST behave over HTTP and `--connect` exactly as over `stdio`: same names, schemas, defaults, limits, results, errors and server-enforced policies (send recipient allow-list and rate limits, download opt-in). No HTTP header, session property, tool argument or stored content can widen a policy.
- **FR-008**: The service MUST refuse a request whose `Origin` header is present (no browser origin is allowed by default) or whose `Host` header is not a loopback name (`localhost`, a `127.0.0.0/8` literal or `[::1]`) with the listening port, before it runs any tool.
- **FR-009**: The service MUST enforce fixed bounds on: request header and body bytes (each body no larger than the input bound the same call has over `stdio`), reply bytes, the read, write and idle times of a connection, open connections, open MCP sessions, an idle session's lifetime, and tool calls in progress across all sessions. A bound that is reached MUST refuse or end only the offending request, connection or session (two exceptions are accepted by the owner, [verification.md](verification.md#owner-decisions): the existing diagnostics-queue overflow stops the process, and connection slots that a local process, with or without the token, keeps taken refuse other clients' new connections). The connection limit MUST be higher than the service's own proxy sessions can open at the session limit. Timeouts MUST NOT cut off a reply within the time its tool contract allows (for example the send deadline). The plan MUST record the concrete values, their rationale and boundary tests for owner review.
- **FR-010**: Process-wide limits that exist today (one send at a time, the send and lookup rate limits, the store's admission, the download cache's single slot) MUST hold across all sessions together, not per session. A call refused by such a limit MUST get the same retryable `busy` (or rate) error as over `stdio`.
- **FR-011**: `serve` MUST stop through the existing orderly path on SIGINT, SIGTERM and Ctrl+C under Windows: stop accepting connections, end sessions, finish or cancel running tool calls within their bounds, then apply the existing quiet-stop order and release the data directory last. It MUST also stop and exit 1 after a latched device storage fault or a terminal ingest failure, as `stdio` does.
- **FR-012**: `stdio --connect <url>` (also `WHATSAPP_MCP_CONNECT`) MUST relay MCP messages between its stdin/stdout and the service at `<url>` without opening the database, taking the data directory lock, or starting a WhatsApp connection. It MUST keep the stdio channel rules: protocol messages only on stdout, diagnostics on stderr, and the same input and output size bounds as embedded `stdio`. A client that stays connected but sends nothing MUST NOT lose its session: the service's idle close is for clients that have gone away (connection exhaustion, accepted in FR-009, can still end a proxy).
- **FR-013**: The proxy MUST obtain the token from the private token file of its data directory (or a setting that is not a command-line argument value) and never from the URL. It MUST accept only an `http` URL whose host is a loopback address or `localhost` and whose path is `/mcp`; it MUST refuse any other scheme or host, a URL that carries credentials, a query or a fragment, and MUST NOT follow redirects.
- **FR-014**: If the service is unreachable, refuses the token, or ends the session, the proxy MUST report a clear reason on stderr and exit non-zero. It MUST NOT fall back to an embedded session or retry with another URL.
- **FR-015**: `stdio` without `--connect` MUST keep D1's embedded behaviour, apart from the protocol rule of FR-017. When it fails with `lock_held`, its message MUST mention that `stdio --connect` reaches a running `serve`, and that stopping the holder by killing it leaves the account unsafe.
- **FR-016**: Diagnostics for HTTP (start, listen address, refused requests by reason, bounds reached, sessions opened and ended) MUST go through the existing logger and diagnostic rules, MUST NOT include the token, request bodies or message content, and MUST be rate-limited so that a flood of refused requests cannot fill the log or the diagnostic queue.
- **FR-017**: Every transport, embedded `stdio` included, MUST offer MCP through the `initialize` handshake only (protocol versions up to 2025-11-25). The 2026-07-28 per-request protocol MUST NOT be offered: `server/discover` is answered "method not found" (over HTTP an earlier check may refuse it with `400`), a request whose metadata names a per-request protocol version is refused, and before a successful `initialize` only `initialize` and `ping` are served. Embedded `stdio` offers 2026-07-28 today, so this changes its behaviour: a client that tries it falls back to `initialize`. No client input may stop the service through the protocol library's internal error path.

### Key Entities

- **Daemon (`serve`)**: The one process that owns the data directory, the WhatsApp session and the MCP tools, and offers them over HTTP.
- **Access token**: The owner's single bearer credential for the daemon, stored privately in the data directory; it can be printed and replaced by the owner.
- **HTTP session**: One MCP client conversation with the daemon, identified by a session ID that is valid only with the token and only until it ends, idles out or the daemon stops.
- **Proxy (`stdio --connect`)**: A short-lived process started by a stdio client; it relays one MCP session to the daemon and owns no account data.

## Success Criteria *(mandatory)*

### Measurable Outcomes

- **SC-001**: In synthetic acceptance, every one of the twelve tools returns the same structured result over HTTP, over `stdio --connect` and over embedded `stdio` for the same seeded data (100% match across all tools and their documented error cases).
- **SC-002**: Of all unauthenticated test requests (missing, wrong, malformed and old tokens, on every method and path, including session creation, streaming, resumption and ending), 100% are refused, and none creates a session, runs a tool, reads stored data or changes anything.
- **SC-003**: With the daemon running, two `--connect` sessions and one direct HTTP client complete 100 interleaved read calls each with zero `lock_held` failures; every call either succeeds or receives a retryable `busy` answer.
- **SC-004**: Each startup refusal case (address in use, invalid address, non-loopback address, unsafe or invalid token file) stops `serve` within 5 seconds with a message that names the cause (on a store already at the current schema; opening the store can take longer, as on the first run after a migration), and in none of them is a WhatsApp connection attempted.
- **SC-005**: Each bound in FR-009 is shown by a boundary test: the over-limit request, connection or session is refused or ended, and a valid call in another session made right after succeeds (for the connection limit, a call made once a slot is free).
- **SC-006**: In 20 runs, a read call made through `--connect` completes within 1 second more than the same call made directly to the daemon in at least 19.
- **SC-007**: In a search of all output captured during the feature's tests (logs at every level, stderr, stdout and diagnostics), the token value appears zero times except in the print command's own stdout.
- **SC-008**: An owner who follows the operator guide can start `serve`, print the token, configure one HTTP client and one `--connect` client, and replace the token, without reading source code.

## Assumptions

- Feature 006–009 tools, their limits and their owner policies are reused unchanged; this feature adds transports, not tools. The MCP login tools stay deferred (`docs/backlog/006-mcp-login-tools.md`).
- One access token for all clients; per-client tokens, scopes and expiry are not in this feature. Replacing the token takes effect when `serve` restarts; a running daemon reads its token at startup, so a restart is part of the documented replacement procedure and also ends every existing session.
- The print command is a separate command (for example a `token` subcommand) and never runs inside an active `stdio` session; its exact name is a plan decision that the operator guide documents. A3's command list is extended by it.
- MCP clients that run in a browser are not supported; non-browser clients such as n8n and Claude Desktop send no `Origin` header.
- The proxy does not reconnect automatically or resume a lost session; the client starts a new one.
- `serve` keeps the existing startup and recovery behaviour of feature 003–005 (saved session, bounded startup retries where allowed, offline recovery after an unsafe run). It does not pair; pairing stays with `pair`.
- Remote access is out of scope (§8.11, 2026-12-11). A client in a container that reaches the host through `host.docker.internal` (for example n8n in Docker) needs host networking or a tunnel; the operator guide says so.
- The webhook (011), release packaging and the README rewrite (012), a REST API (D17), and service installation (D5) are out of scope.

## Security

**Assets and boundaries**: The access token; the WhatsApp session and everything the tools can read, send or download; the local network port. Boundaries: network client to `/mcp`; web browser to the loopback port; stdio client to the proxy; proxy to daemon; daemon to the data directory and the account.

- **F01**: FR-006 and FR-007 implement the 2026-12-11 decision in §8.11: the token holder is the owner's local client, under the existing read, send and download policies. Tests: the send allow-list, rate limits and download opt-in deny the same calls over HTTP, `--connect` and `stdio`, with nothing sent, fetched or written; rate limits count across all sessions together; no header, session property or argument widens a policy. A client that holds the token can still be mistaken or prompt-injected within what the policies allow; configurable read restrictions stay in `docs/backlog/006-configurable-read-access.md`.
- **F02**: FR-001, FR-008 and FR-013 implement the 2026-12-11 loopback-only decision in §8.11, so plain HTTP never leaves the machine. Tests: non-loopback listen addresses and `--connect` URLs (including `https`, LAN addresses and host names that resolve off-loopback) are refused before any connection; a token is required on loopback too; hostile `Origin` and `Host` headers, credential-bearing and redirecting `--connect` URLs, and every method of the MCP session lifecycle without a token are refused. Remote transport (TLS, tunnel, reverse proxy) is deferred to a later owner decision.
- **F03**: The token file and data directory use the existing private-file rules; test them natively on each platform claimed.
- **F04**: FR-004 and FR-005 cover generation, private storage, printing and replacement. Tests: unsafe, linked and invalid token files are refused unchanged; the old token fails on new and existing sessions after replacement; the token never appears in captured output (SC-007). The webhook key belongs to 011.
- **F05/F06**: Unchanged: the same send and download tools, with the containment and ffmpeg rules of features 008 and 009, now also reached through HTTP and `--connect`. F01's parity tests cover that.
- **F09/F10**: FR-009, FR-010 and FR-016 bound bytes, time, connections, sessions, concurrent calls and diagnostics. Tests: oversized and slow requests, connection and session floods, idle sessions and refused-request floods end at their bounds without affecting other sessions, except the connection exhaustion that FR-009 records as accepted.
- **F11**: FR-016 keeps HTTP diagnostics free of secrets and message content. A security audit trail of requests is not added here.
- **F14**: Partly: the operator guide gives the response to a suspected token leak (`token --new`, restart, reconfigure clients). Account-compromise recovery stays open.
- **F15/F16**: Any new dependency must be pure Go and justified in the plan; the MCP SDK's HTTP transport version is the pinned one (D15).

Automated tests use synthetic data, the fake account boundary and local HTTP test servers; they never touch a real account. This feature needs no real-account acceptance (roadmap: "no"); any manual run against a real account still needs the owner's permission for each step and is recorded in the feature's verification record.
