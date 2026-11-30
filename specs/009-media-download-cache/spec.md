# Feature Specification: Media Download and Cache

**Feature Branch**: `009-media-download-cache`

**Created**: 2026-11-30

**Status**: Draft

**Input**: [Roadmap item 009](../../docs/roadmap.md#009-media-download-and-cache): Download a message's media on demand into a local cache and return its absolute path, with deterministic filenames and optional retention.

**Source requirements**: [Project specification](../../docs/specification.md) P7, S5, S6, M10 (`media_retention_days`), C2/C4, M4/M5, Q3/Q4 and the session and access decisions in §8.11. Preserve the relevant behavior from §3.9 and §4.4 without carrying over public file permissions, incorrect cache association (§6 #12/#14), or success-shaped errors.

## User Scenarios & Testing *(mandatory)*

### User Story 1 - Retrieve a received attachment (Priority: P1)

The owner asks their local assistant for an attachment from a known message. The assistant returns a path to the completed file on the machine running WhatsApp MCP, or an error that explains why it could not provide the file.

**Why this priority**: A message's caption or description is not a substitute for the attachment itself.

**Independent Test**: Seed messages with synthetic image, video, audio, and document attachments. Request each through the local tool and compare the saved bytes with the expected attachment.

**Acceptance Scenarios**:

1. **Given** an authorized request for a stored message with available media and no cached file, **When** the caller supplies its chat and message IDs, **Then** it receives an absolute path under the private downloads directory to the complete, verified attachment.
2. **Given** invalid identifiers, a missing message, a text-only message, or unusable download information on a cache miss, **When** the caller requests its media, **Then** the tool returns the corresponding error without contacting WhatsApp or creating a cache entry.
3. **Given** the authorized session is unavailable, the media has expired upstream, or retrieval is interrupted, **When** a cache miss cannot be fulfilled, **Then** the tool returns an actionable error without a success path, a usable partial entry, or automatic account recovery.
4. **Given** the owner has not enabled downloads, **When** the caller requests either a cached or uncached attachment, **Then** the tool explains how to enable downloads and does not look up the attachment, return its path, contact WhatsApp, or change the cache on the caller's behalf. Request arguments and stored message text cannot enable the feature.

### User Story 2 - Reuse an existing download (Priority: P2)

The owner can ask for the same attachment again without spending time or bandwidth retrieving it again.

**Why this priority**: A local copy remains useful when the original is no longer available, and repeat requests should not create duplicates.

**Independent Test**: Download a synthetic attachment once, then disable the fake account connection and request the same attachment again.

**Acceptance Scenarios**:

1. **Given** a verified, nonexpired cached attachment and an authorized caller, **When** the caller requests it and is admitted, **Then** the tool returns the same path with no remote fetch, even if the session is offline. Under contention it returns `busy` without looking up the attachment; a later admitted retry can reuse the file.
2. **Given** same-type attachments with the same message ID in two chats, **When** the caller requests both, **Then** each path leads to the correct attachment and neither overwrites or serves the other.
3. **Given** overlapping requests for the same uncached attachment, **When** they run concurrently, **Then** successful requests return the same complete file and no second retained copy or partial success appears.

### User Story 3 - Limit how long downloads stay on disk (Priority: P3)

The owner can opt in to automatic cleanup of older downloads without deleting their WhatsApp message history or unrelated local files.

**Why this priority**: Downloaded attachments are private and can take up disk space long after their original use.

**Independent Test**: Seed current, expired, and unrelated files, then start local operation with retention enabled and disabled and compare what remains.

**Acceptance Scenarios**:

1. **Given** a positive retention setting, **When** the cache is swept, **Then** eligible cache entries at or beyond the configured age are removed and younger entries and unrelated files are unchanged.
2. **Given** the setting is omitted or zero, **When** local operation starts or an old entry is requested, **Then** age alone neither deletes it nor blocks a valid cache hit.
3. **Given** a cached entry expires while the application is running, **When** it is next requested, **Then** it is not returned as a hit; an authorized caller can obtain a fresh copy if the source is still available.

### Edge Cases

- Identical processing timestamps, repeated message IDs across chats, and sender-controlled filenames must never cause cache collisions or determine filesystem destinations.
- Missing, oversized, altered, or unexpectedly linked entries are not cache hits. Unsafe entries are refused without following them or modifying their targets.
- Denied requests, stalled transfers, integrity failures, capacity exhaustion, concurrent cleanup, and shutdown must never expose partial media or leave ongoing work after ownership is released.
- An expired file that cannot safely be removed is not served. Cleanup reports the failure without deleting unrelated data or blocking unrelated message reads.

## Requirements *(mandatory)*

### Functional Requirements

- **FR-001**: `download_media` MUST accept both `chat_jid` and `message_id`, require nonempty valid values, and resolve only that stored message. It MUST NOT select a message by ID alone or accept a caller-selected URL, filesystem destination, or media bytes.
- **FR-002**: The tool MUST require the owner-controlled startup setting `media_download_enabled`, off by default. An invalid value MUST fail startup with a clear error. Enabling it allows the owner-launched local embedded stdio client to retrieve cached or uncached attachments for any stored chat. When off, the tool MUST return an error naming the setting before looking up or disclosing the attachment, initiating retrieval, or making request-driven cache changes. Tool arguments and stored content cannot grant permission. This gate does not delete existing files or override independently configured age-based maintenance.
- **FR-003**: On an authorized cache miss for a supported stored image, video, audio (including a voice note), or document, the tool MUST use that message's validated download information and the already-authorized session to obtain and verify the attachment. It MUST publish a complete file only after successful verification, never initiate pairing, reconnect, recovery, or a phone-side media re-request, and never automatically open, render, convert, execute, or forward the content.
- **FR-004**: The destination MUST be beneath `<data dir>/downloads/`, independent of the working directory. The filename MUST be derived deterministically from message ID and media type and scoped to the chat so distinct supported message identities cannot overwrite or retrieve each other's attachments. Names MUST NOT depend on processing time or raw sender-provided filenames.
- **FR-005**: An admitted, authorized request for a verified, nonexpired cache entry correctly associated with the current message MUST return the same absolute path without an upstream request. Concurrent access and cleanup MUST NOT result in a wrong file, duplicate retained copy, or partial hit.
- **FR-006**: A successful tool result MUST return `file_path` as an absolute path on the application's host in structured output and in a human-readable rendering. Failures MUST be tool errors, not success-shaped responses, and distinguish invalid input, authorization denial, missing message, non-media message, incomplete or invalid download information, a stored attachment that changed during verification or retrieval, unavailable connection or attachment, failed verification, and local I/O or capacity failures. No failure may claim a successful file path.
- **FR-007**: The operator MUST be able to configure `media_retention_days` in whole days; absent or zero disables age-based cleanup and invalid values fail startup with a clear error. When enabled, sweep eligible entries at startup and during continued local operation, make progress even under sustained download calls, and never reuse an expired entry even between sweeps. An entry expires at the configured number of 24-hour periods after successful caching; serving it does not refresh its age. Age cleanup MUST affect only verified, feature-owned cache entries, not chat records, source media, or unrelated files. Report cleanup failures without treating the sweep as successful.
- **FR-008**: Downloads, temporary files and cache maintenance MUST use private storage (owner-only on Unix; intended user, SYSTEM, and Administrators on Windows). Validate the actual objects used; refuse links or aliases that bypass the private boundary and non-regular targets. Refuse unsafe permissions on existing paths with an actionable platform-specific corrective command, without running it automatically. A failure MUST leave existing valid downloads and unrelated files intact. Reclaim only confirmed feature-owned incomplete artifacts after interrupted work.
- **FR-009**: Enforce finite ceilings on actual transfer and expanded media bytes, memory and disk consumption, cache bytes and entry count, pending and active work, request duration and cleanup work. Refuse work that cannot fit within limits or would compromise protected storage, including when retention is off. Reconcile confirmed-absent indexed files in bounded batches even with age cleanup off so stale records cannot permanently consume quota. Stop work on cancellation or session retirement, leave no reusable partial entry, and preserve existing shutdown and data-directory ownership guarantees. Before implementation, the plan MUST record concrete limits, their rationale and boundary tests for owner review; no receive-resource exception applies to this feature.
- **FR-010**: Treat stored source information and media contents as untrusted. Validate source metadata lengths, types and retrieval destinations before use; retrieval MUST be confined to the supported WhatsApp media service, with no arbitrary destinations from stored metadata. Diagnostics MUST identify the operation and outcome without exposing media contents, keys, hashes, source URLs or unnecessary paths. In local stdio mode diagnostics MUST not appear on the protocol channel.

### Clarification: Cache Contention

**Can an authorized hit be refused while the cache is occupied?** Yes. There is one shared slot and no request queue. Both hits and misses return retryable `busy` if the slot is occupied or reserved for a due maintenance batch, before any message lookup, upstream fetch, or request-driven cache change. Independent maintenance does not require download authorization. This does not change the local-only opt-in policy.

### Key Entities *(include if feature involves data)*

- **Stored message**: The chat and message identifiers, supported media type, and existing information needed to verify and fetch its attachment.
- **Cached attachment**: A verified local copy associated with one stored message and media type, with a deterministic location and a successful-cache time used for retention.
- **Retention policy**: The operator's optional maximum age for cached attachments; independent of message retention and the cache's capacity ceilings.

## Success Criteria *(mandatory)*

### Measurable Outcomes

- **SC-001**: In synthetic acceptance, one image, one video, one voice note and one document can each be located and read at the reported path on the first valid, authorized request, with all four files matching the expected content.
- **SC-002**: In a controlled run of 20 sequential requests for one verified, nonexpired attachment, including 10 with the account offline, all 20 return the same path and none fetch the media again. At least 19 of those 20 cache hits return within 1 second for a 1 MiB attachment on a supported local test machine with no other active request.
- **SC-003**: With a one-day retention setting, a sweep removes all eligible test entries at or past 24 hours, retains all younger entries and leaves unrelated files unchanged. With retention disabled, the same fixtures lose zero completed entries to age-based cleanup.
- **SC-004**: Every denial and failure scenario ends without a success path or disclosure of download credentials. The agreed resource-limit tests show that over-limit requests stop within the documented ceilings and do not affect the next valid request or unrelated data.
- **SC-005**: In separately authorized manual acceptance, the operator can locate and recognize the intended received image, voice note and document from the three paths returned. Record each unperformed action as not verified; automated acceptance never touches a real account.

## Assumptions

- Feature 005 supplies stored media information and the existing secure session lifecycle; feature 006 supplies the embedded local stdio tool surface. No dependency on new send behavior or remote HTTP is assumed.
- The cache holds disposable local copies, not a backup. Unavailable upstream files are not guaranteed to be recoverable. Paths identify files on the host and are not file transfers, permissions grants, or permanent links.
- Retention defaults to off (M10). For a predictable minimum feature, age is measured from successful caching; no least-recently-used eviction is implied when the hard capacity ceiling is reached. The operator is told that files persist until removed and that age-based deletion does not erase downstream copies or backups.
- No automatic downloads on ingest, user-selected output directory, media search or preview, new message types, new account workflows, migration of old caches, remote HTTP/proxy access (010), or webhook export (011).

## Security

**Assets and boundaries**: Private attachment bytes, download credentials, message/chat identity, the session, local disk, and unrelated files. The boundaries are the local caller to the tool, external sender and stored message data to retrieval, the session to the media service, and the cache to the filesystem and other local identities.

- **F01**: FR-002 implements the 2026-11-30 opt-in decision in project specification §8.11. Denial tests cover cached and uncached requests, including attempted overrides through tool inputs and stored content. Once enabled, a mistaken or prompt-injected local client can still request attachments from any stored chat. The existing stored-read policy and send allow-list do not grant download authority. Remote exposure remains out of scope until feature 010 handles its access boundary. No design decision grants permission for real-account acceptance.
- **F03/F05/F06**: FR-003 through FR-005 and FR-008 protect plaintext downloads, prevent cross-chat substitution and keep cached media inert. Test unsafe permissions, path substitutions and aliases, links (including hard links where applicable), non-regular entries, and duplicate message IDs. Exercise controls natively on each platform claimed; a cross-build is not evidence of access protection.
- **F09/F10**: FR-001, FR-003, FR-009 and FR-010 require validation and bounded work on actual consumption. Test rejected destinations and malformed metadata, oversized or stalled synthetic media, interrupted requests, saturation, low disk and concurrent retention. Show no unauthorized fetch, published partial file, out-of-scope write or delete, or newly initiated account action.
- **F11/F12**: FR-006, FR-007 and FR-010 cover safe errors, retention boundaries and minimal diagnostics. Test diagnostic redaction at all levels and prove cleanup cannot remove unrelated data. Broader audit, privacy and decommissioning guidance belongs to release feature 012; downstream disclosure is not prevented by local retention.
- **F15**: Preserve existing dependency and build checks. Changing the approved account dependency is a separate owner decision; release provenance and distribution assurance belong to 012.

Automated acceptance uses synthetic media and a fake account boundary through the local tool surface (Q3). Record security evidence and its limitations in the feature's verification record. Manual acceptance follows Q4 and requires the user's separate permission for each real-account action, including each download.
