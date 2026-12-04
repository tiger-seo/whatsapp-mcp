# Phase 0 Research: Media Download and Cache

Source inspection only, 2026-11-30. No live service, dependency change, or implementation test. The design choices below resolve the planning questions; the [plan](plan.md) separately gates implementation on feasibility evidence and owner review.

## R1. Session, source and verification

**Decision**: Add a narrow generation-owned download port patterned on `internal/wa/send.go`. Use the exact `go.mod` replacement `github.com/tiger-seo/whatsmeow v0.0.0-20261130225948-dc20f32f0d24` (`bedcf01` plus the context-aware media connection lock, owner decision 2026-12-01), specifically `DownloadMediaWithPathToFile`, with a capped, cancellable file wrapper. Supply only the supported type, a validated service-relative direct path, key and both hashes. Validate the stored length independently and recheck the resulting plaintext length and SHA-256 on the open handle before publication. No connection-start, reconnect, phone retry or recovery APIs are reachable from this port.

**Rationale**: The pin's `download-to-file.go` streams via `io.Copy`, authenticates the encrypted digest and MAC, decrypts in place in bounded chunks (`util/cbcutil/cbc.go`), then checks the plaintext digest. The `*os.File` fast path can preallocate from a response header; the wrapper disables that path and caps all seeks, reads, writes and truncates. A nil result with zero media hosts is possible; nil is not proof. A retry seeks but does not truncate, so the attachment-scoped HTTP adapter resets the same scratch handle before each permitted GET, and independently counts a completed, exact-length body. Keep the generation's fence and existing history/upload HTTP behavior (`internal/wa/session.go`, `http.go`, `fence.go`). The approved library log bridge drops formatting arguments; never pass raw library errors into app diagnostics or MCP.

**Alternatives considered**: `Download`/`io.ReadAll` needs full-content buffering; caller/stored absolute URLs permit destination confusion; reimplementing the crypto protocol or changing the pin is unnecessary unless the feasibility gate fails and the design is revisited. Media-connection discovery and cancellation (including contention on the pin's `mediaConnLock`) must be exercised with the simulator, not assumed from a context parameter.

## R2. Bounds and admission

**Decision**: Select the fixed budgets in [plan.md](plan.md#resource-budgets) for owner review. Preserve the existing 16 MiB response and 10 s per-GET ceilings; choose a 15 MiB plaintext cap and a finite aggregate body and attempt cap. Keep the MCP connection guard's existing one-tool credit and ordinary frame bound, classify downloads by name for their own deadline, and add one process-wide cache operation slot with no waiting queue. Competing calls that cannot immediately acquire the slot return `busy`; a later retry uses the published entry. Maintenance uses the same slot and yields between units.

**Rationale**: One slot bounds simultaneous hashing, scratch and pending work without a new queue, and keeps cleanup out of hit/publication critical sections. The cap fits the pinned CBC and MAC overhead without raising the history limit. With no compression, container parsing or conversion, decrypted bytes are the only expansion budget. Detached work would invalidate both the memory bound and single-owner shutdown; hold admission through actual return.

**Alternatives considered**: Parallel downloads or coalescing waiters need more admitted memory and reservation complexity; the SDK's handler middleware is too late for admission; age-based cleanup alone cannot bound disk when retention is disabled. A short per-attempt timeout alone does not bound retries or response bytes.

**Review refinement**: A due maintenance batch takes the next free slot; callers are not queued and even hits may get `busy`. Confirmed-absence reconciliation remains enabled for an existing cache when age retention is off. Check logical size, cache-attributable allocation and store free-space headroom separately; the native allocation bound is a feasibility gate, not an inference from free-space measurements.

## R3. Identity, durability and native safety

**Decision**: Use `internal/store`'s `MediaInfo` and a bounded embedded SQLite cache-index migration in the same database. Key names by chat/message/type; associate reusable content by type, authenticated plaintext hash and verified length. Use a private no-follow root with exclusive staging, verified open-handle identity, atomic no-replace publication and a durable ownership journal. Use the existing standard library and `x/sys` with native operations in `internal/private` where Go's generic file helpers do not guarantee the needed semantics.

**Rationale**: Messages are keyed by `(chat_jid, id)`; LID merge does not transfer cache ownership to the surviving chat. Upserts can change metadata. Rehashing catches same-size alterations; direct path, key or CDN location changes alone do not change the identity of already verified plaintext. `internal/private/private.go` and platform files provide useful checks, but ordinary Unix `OpenFile` is not a strict owner-only check, final no-follow is not ancestor confinement, and the Windows create path does not provide the required exclusive-create guarantee. Ownership evidence must survive a crash; names alone never authorize deletion. Cache safety assumes the existing trusted private data-root boundary, not protection from the owner or a privileged process changing a pathname after return.

**Alternatives considered**: A directory scan or mtime alone can't establish ownership, integrity, stable age or bounded work. Sidecar manifests add another publication boundary; unconditional rename can overwrite unrelated files. Cross-builds cannot establish native privacy, file identity, atomic publication or safe removal.

**Review refinement**: Keep a positively identified old file at a fixed, charged rollback name until replacement commits. A second message change or failed database commit must not destroy the previous file. The durable journal outcome determines whether recovery restores the old file or cleans up after the committed replacement.

## R4. Tool and operator integration

**Decision**: Follow the raw-input and result pattern in `internal/mcp/send_tools.go` and `send_results.go` behind a download-only interface. Wire only `runStdio`; use configuration descriptors in `internal/config/setting.go` for typed TOML, flag and environment values. Retention and download authority are independent. Ownership and safe file preparation remain under the data-directory lock, outside configuration parsing.

**Rationale**: go-sdk v1.8.0 already provides discoverable schemas, guarded stdio and in-memory transport. Explicit raw validation handles duplicate and unknown fields. The config registry preserves startup validation and flag > environment > TOML > default precedence. The required owner opt-in denies both offline hits and misses before service work, without claiming protection from unintended requests once enabled.

**Alternatives considered**: Hiding the tool makes denial opaque; a per-request switch would let the caller grant authority. Registering for daemon or proxy modes crosses the authorization boundary reserved for feature 010. Using a real account in automated tests violates the constitution.
