---
description: "Implementation tasks for Media Download and Cache"
---

# Tasks: Media Download and Cache

**Input**: [Spec](spec.md), [plan](plan.md), [research](research.md), [data model](data-model.md), [tool contract](contracts/download-media.md), [quickstart](quickstart.md), and `.specify/memory/constitution.md`.

**Format**: `[ID] [P?] [Story?] Description`. `[P]` marks separate files with no unmet dependencies once the stated prerequisite or phase is complete. Paths are relative to the repository root. Write the story tests first and observe the expected failures. Automated work uses temporary private data and synthetic fixtures only; no production account, CDN, or dependency upgrade.

## Phase 1: Setup and Feasibility

**Purpose**: Prove the design in scratch work before any production change. Use Go 1.27.4, `CGO_ENABLED=0`, and the exact pins in `go.mod`. T002-T004 use separate scratch harnesses, not production code or `/speckit-implement`.

- [ ] T001 Confirm the roadmap baseline, exact dependencies in `go.mod`, existing CI targets in `.github/workflows/ci.yml`, and scratch-only fixture/probe plan in `specs/009-media-download-cache/feasibility.md`.
- [ ] T002 [P] Run the pinned `DownloadMediaWithPathToFile` scratch simulator at `D:/tmp/kilo/009-media-feasibility/network_test.go`: prove authenticated streaming, approved HTTPS destination confinement, exact body/attempt ceilings, retry stage reset, no-host behavior, live heap bound, cancellation under media-discovery contention, and retirement/quiet-stop order without changing history or upload behavior.
- [ ] T003 [P] Run the native-private-storage scratch probe at `D:/tmp/kilo/009-media-feasibility/private_test.go` and on equivalent native Linux/macOS roots: prove pinned-root privacy, exclusive creation, durable ownership marker and identity, no-replace publication, exact-object removal and crash recovery; show fail-closed behavior where capabilities are absent. Record OS, architecture and filesystem, not just cross-builds.
- [ ] T004 [P] Run the scratch SQLite and quota probe at `D:/tmp/kilo/009-media-feasibility/cache_test.go`: verify transactional reservation at exact count/byte/disk bounds, rollback/restart behavior with pending metadata, and bounded startup and continuation including one max-size file. Verify existing protected store headroom and WAL accounting.
- [ ] T005 Consolidate T002-T004 into `specs/009-media-download-cache/feasibility.md` and commit it via the authorized workflow with `**Status**: Verified` only when every required control is demonstrated. Record commands, dates, platform/fixture coverage, results and limitations; stop and revise the design for any failed gate, without assuming a dependency change or exception.
- [ ] T006 Create the `Owner reviews` table in `specs/009-media-download-cache/verification.md`, authorize review of the committed feature directory including `tasks.md` and verified feasibility, run `.claude/agents/owner-judge.md` in design mode, and record date, reviewed commit, verdict and owner decision. Confirm `.claude/hooks/owner-review-gate.sh` accepts only a current design `PASS` covering this evidence; `BLOCK`, stale evidence, or a scoped `CONCERNS` does not clear this gate.

## Phase 2: Foundational Prerequisites

**Purpose**: Shared settings, storage primitives, budgets and ports. All work here requires T006; no story starts until the foundation passes.

- [ ] T007 [P] Register `media_download_enabled` and `media_retention_days` in `internal/config/setting.go` and `internal/config/config.go`; add precedence, no-I/O and invalid-startup tests in `internal/config/download_settings_test.go`. Enforce “Boolean, default `false`. TOML uses a native boolean; CLI/environment accept `true` or `false`.” Enforce “Whole decimal days `0` through `36500`, default `0` (age disabled). TOML uses a native integer.” Provide the exact names and flag > env > TOML > default order in the contract.
- [ ] T008 [P] Add the bounded migration `internal/store/migrations/0004_media_cache.sql` and guarded query/journal facade `internal/store/media_cache.go`, tested in `internal/store/media_cache_test.go` against temporary SQLite. No second database, cascade delete, or write to message history. Enforce “Canonical chat JID, message ID and supported media type; unique.” Enforce “Verified plaintext count and SHA-256. A pending entry records the expected values. No media key, encrypted hash, URL, or sender filename in the index.” Enforce “`reserved`, `staged`, `verified`, `ready`, or `removing`; only `ready` has a successful-cache UTC instant (RFC 3339 if rendered). Never update this instant on access.” Persist bounded dual ownership evidence for replacement; verify count/sum caps and commit-time message association in the same write transaction.
- [ ] T009 [P] Implement pinned-root, open-handle privacy, exclusive same-volume staging, no-replace publishing, file and directory durability, and exact-object removal in `internal/private/cache.go`, `internal/private/cache_linux.go`, `internal/private/cache_darwin.go` and `internal/private/cache_windows.go`. Implement “Root and stable native file identity plus a fresh random ownership marker bound to the object, not just its basename or timestamp.” Persist it using protected native metadata; “Unsupported or ambiguous identity/marker behavior fails closed.” In `internal/private/cache_test.go`, verify linked/non-regular targets, unsafe modes or ACLs, aliases, root substitutions, marker mismatches, preservation of unrelated data, and denied access by unrelated identities. See T003 for native acceptance, not proxy-based or cross-build claims.
- [ ] T010 [P] Add the fakeable generation lease/download interface and typed safe failures in `internal/media/downloadapi/downloadapi.go`. Define explicit cancellation and return semantics, no client dependency, and no pairing, reconnect, recovery or phone-side re-request capabilities. Keep the lease through publish/abort cleanup; test doubles use the same interface.
- [ ] T011 [P] Implement and unit-test shared slot/deadline, buffer, reservation and fresh disk admission in `internal/media/cache_limits.go` and `internal/media/cache_limits_test.go`. Enforce one active operation, zero queued, `busy` on contention, 15 MiB plaintext, one <=16 MiB stage, <=1 GiB retained/reserved logical bytes, <=1,024 entries, <=256 KiB application buffer usage and <=32 KiB chunks. Keep 512 MiB store headroom plus remaining advertised work and 1 MiB margin; probe before reservation and at most 32 KiB apart during writes. Verify just-under/exact/just-over behavior and simulated ENOSPC with retention off; do not add eviction.
- [ ] T012 After T008 and T009, implement the shared state transitions and bounded startup reconciliation in `internal/media/cache_journal.go`, with crash injection in `internal/media/cache_journal_test.go`. Enforce “The directory uses one fixed reserved stage name; exclusive create, no follow, same volume as final.” Read/write the exact owned handles, flush before state advance, and release rows/quota only on confirmed absence or durable removal. Recover positively identified stage or verified orphan only; leave unknown or conflicting objects untouched, block new fills for unexplained stage artifacts, and allow independent valid hits once US2 is present. Cover interruption before/after each journal change, rename, remove and commit.

**Checkpoint**: The settings, private cache substrate, quota, and narrow ports can be exercised without an account.

## Phase 3: User Story 1 - Retrieve a Received Attachment (P1, MVP)

**Goal**: An explicitly opted-in local embedded stdio caller gets the absolute private path to a complete, verified attachment, or a recognizable tool error.

**Independent test**: Seed synthetic image, video, voice note and document messages in a temporary store; request each through the real guarded SDK/in-memory surface with a fake download port and compare the four files byte for byte. Test disabled cached and uncached requests without needing US2: seed an existing cache entry and assert zero calls to lookup, cache, or account ports on denial.

### Tests for US1

- [ ] T013 [P] [US1] Add the `download_media` schema and results contract tests in `internal/mcp/download_tools_test.go`: local-only discovery, two required nonempty strings, 256/257-byte bounds, missing/null/duplicate/unknown/wrong-type input and malformed encodings, matching JSON text and structured content, open-world/mutating annotations and every stable tool error code. Prove a valid disabled request cannot be enabled by input or stored content and has zero lookup, file or fetch side effects.
- [ ] T014 [P] [US1] Add simulator and failure tests in `internal/wa/download_simulator_test.go`: exact authentication/size, short or trailing body, wrong MAC/digest, stalled body, unrecognized destination, redirect, excessive or zero hosts, 3-GET cap across retries, reset between attempts, redaction and retirement during transfer, media discovery and commit cleanup. Confirm only test fixtures resolve approved hostnames to a local listener and adjacent send/history bounds still pass.
- [ ] T015 [P] [US1] Add four-fixture end-to-end cases in `cmd/whatsapp-mcp/download_stdio_test.go` using the native pipe and fake account, asserting absolute private paths, exact bytes, protocol-only stdout, denied/expired upstream/offline/interrupted requests, and no account workflow or media execution. Verify `serve` and `--connect` do not register this tool.

### Implementation for US1

- [ ] T016 [US1] Implement cache-key derivation in `internal/media/cache_key.go` and same-snapshot stored-media validation around `internal/store/queries.go`. Enforce “Lowercase SHA-256 of versioned, length-prefixed key fields plus a fixed `.bin` suffix, under the verified downloads root. Check index uniqueness and fail closed on a digest/path collision, never overwrite.” Enforce “Only image, video, audio (voice notes use audio), and document are supported.” Use the existing validators and canonical chat/message pair without alias/ID fallback or ingest changes. Require positive bounded length, both 32-byte hashes, 32-byte key and a <=4 KiB validated service-relative direct path on misses; ignore stored URL, MIME and filename for retrieval and naming.
- [ ] T017 [US1] Implement the attachment-specific HTTPS policy and bounded body accounting in `internal/wa/download_http.go`, integrating classification in `internal/wa/http.go` and `internal/wa/session.go`. Enforce the plan's path/query and host policy, verified TLS default port, no proxies/redirects/credentials/decompression, fresh HTTP/1.1 connections; reject non-identity encodings and count <=3 GETs, <=10 s and <=16 MiB actual body per attempt including overflow detection, <=48 MiB aggregate, and <=64 KiB headers per attempt. Require exact `16 * (floor(plaintext/16) + 1) + 10` body length; retain existing history and upload policies.
- [ ] T018 [US1] Implement the bounded scratch wrapper and exact-pin streaming adapter in `internal/wa/download.go` and integrate retirement in `internal/wa/owner.go`. Admit only the connected current nonretiring generation, use its fence, reset the same stage before each admitted GET, constrain actual file I/O without `*os.File` preallocation, and require authenticated encrypted digest/MAC and plaintext digest plus one completed exact transfer. Propagate cancellation without detaching; no new account action or quiet-stop allow-list relaxation. Keep the lease through publication/cleanup and retain work accounting through actual return.
- [ ] T019 [US1] Implement the opt-in gate and miss pipeline in `internal/media/download_service.go`: deny before store/cache/session work; use nonwaiting slot and tracked lifetime; reserve, stream inert bytes, independently check exact length and plaintext hash on the handle, recheck current association, then journal, publish and commit under the deadline. Translate expected failures without sensitive data; cancellation before commit leaves no ready hit, and lost response after commit leaves only the verified file.
- [ ] T020 [US1] Register a guarded `download_media` handler in `internal/mcp/download_tools.go`, implement safe result rendering in `internal/mcp/download_results.go`, and classify it in `internal/mcp/connection.go` and `internal/mcp/server.go`. Keep the 64 KiB input frame and one-tool credit, use 60 s work/65 s guard from admission through response, and hold credits until actual release. Log fixed operation/outcome categories on stderr only; do not use send-specific late success.
- [ ] T021 [US1] Wire only embedded stdio in `cmd/whatsapp-mcp/commands.go`: prepare roots under the app lock, register even when disabled, run bounded reconciliation before serving when the cache is in use, and seal, cancel, drain and close in the existing ownership order. Hold cache app lifetime for maintenance and hits as well as misses; a late OS call cannot detach or cause early lock release. Run T013-T015 and record the US1 checkpoint in `specs/009-media-download-cache/verification.md`.

## Phase 4: User Story 2 - Reuse an Existing Download (P2)

**Goal**: Reuse the same verified path offline and keep chat/message identities isolated under overlap, metadata changes and LID merges.

**Independent test**: Fill a 1 MiB synthetic entry once, then exercise 20 sequential hits, retiring the session for the last 10. All return the same path without another fetch; at least 19 take at most one second on the recorded idle native test machine. Exercise separate chats and overlapping requests without enabling retention.

### Tests for US2

- [ ] T022 [P] [US2] Add the 20-hit timing/offline test, duplicate message IDs with same-type attachments and equal timestamps in distinct chats, malicious sender filenames, and same/distinct-key contention cases in `internal/mcp/download_cache_test.go`; verify one retained file per key and no second fetch during busy admission.
- [ ] T023 [P] [US2] Add cache integrity and association tests in `internal/media/download_hit_test.go`: missing, oversized, same-size altered, hard-linked and substituted files; current hash/length mismatch; metadata race, LID merge and collision; replacement crash states. Verify unsafe objects are neither served nor overwritten, unchanged transport metadata identity still hits, and a failed refresh preserves a still-valid old file.

### Implementation for US2

- [ ] T024 [US2] Add verified hits before session admission in `internal/media/download_hit.go` and `internal/media/download_service.go`. Enforce “Key, encrypted hash, and source locator are required for a miss, not for reuse of already verified plaintext. The current row must supply a valid plaintext hash for either case; a present current length must match on a hit.” Validate identity, privacy, single link, size, hash and final path binding on each hit and recheck current association. “Do not migrate or reassign cache entries when LID chats merge.” Return the same absolute path with no upstream or age refresh; use started-at time only for request budgets, never for filename or expiry refresh.
- [ ] T025 [US2] Implement bounded stale association replacement in `internal/media/cache_replacement.go` with the T008 journal: “Journal both identities in the same bounded record during replacement and charge both sizes until the old file is gone.” Verify new stage and current row before proven stale removal, then no-replace publish; transport metadata changes alone never trigger it. Confirm absence before releasing a missing-file row; refuse corrupt, unrelated and ambiguous conflicts. Run T022-T023 and record results in `specs/009-media-download-cache/verification.md`.

## Phase 5: User Story 3 - Limit How Long Downloads Stay on Disk (P3)

**Goal**: Optional age cleanup preserves younger files, unrelated data and chat history, without ever serving expired files between sweeps.

**Independent test**: Seed younger, exactly 24-hour-old, older, and unrelated fixture files. Compare startup and periodic behavior with retention set to one day or zero, including a run with downloads disabled. Use a clock injection, not sleeps.

### Tests for US3

- [ ] T026 [P] [US3] Add retention table and bounded scheduler tests in `internal/media/cache_retention_test.go`: cutoff under/at/over 24 h, clock rollback, zero omission and explicit zero, >16 rows, one max-size file per progress case, count/time/read limits, 5 s continuation and 5 min fresh cycle, unrelated records, cleanup failures and safe removal recovery.
- [ ] T027 [P] [US3] Add stdio/MCP integration cases in `cmd/whatsapp-mcp/download_retention_test.go` for startup and continued operation with downloads denied, expired-between-sweeps refresh, unavailable source, unsafe removal, and download/sweep/shutdown contention. Confirm unaffected message reads and no premature lock release or false successful sweep report.

### Implementation for US3

- [ ] T028 [US3] Implement expiry-at-use and safe removal in `internal/media/cache_retention.go` and `internal/media/download_hit.go`. Enforce “`media_retention_days` is independent of `media_download_enabled` and quota. `0` disables age deletion. For a positive whole number, expiry is at `cached_at + days * 24h`, inclusive, using UTC. A clock earlier than `cached_at` does not cause premature eviction.” Check expiry before returning even between passes; only remove verified owned entries and allow fresh fill after safe deletion. Do not serve or overwrite an expired entry that cannot safely be removed.
- [ ] T029 [US3] Wire the first bounded batch before accepting requests and continuing sweeps in `internal/media/cache_sweep.go` and `cmd/whatsapp-mcp/commands.go`. Share the slot and lifetime lease, retain an in-memory ordered cursor, cap each batch at 16 rows, 2 s or 16 MiB of verification reads, resume incomplete passes on 5 s ticks and begin fresh passes after 5 min. No unbounded filesystem scan; report partial failures, skip busy ticks without starving continuation, and stop/drain on shutdown. Run T026-T027 and record evidence in `specs/009-media-download-cache/verification.md`.

## Final Phase: Polish and Cross-Cutting Concerns

- [ ] T030 [P] Document defaults, opt-in scope, bounds, private plaintext, nonpermanent paths, disk-full remediation and retention behavior in `OPERATIONS.md`. Include safe permission remediation without silently altering existing paths and clarify that retention cannot erase copies or backups.
- [ ] T031 [P] Run the automated commands in `specs/009-media-download-cache/quickstart.md`, including focused and full tests, gofmt, vet, module verification, reachable-vulnerability scan and all five CGO-free builds defined in `.github/workflows/ci.yml`. Separately run native Windows/Linux/macOS permissions, crash and pipe checks and measure the documented memory/transfer limits; retain results for T032 and distinguish the filesystem platforms actually exercised.
- [ ] T032 Consolidate T031 and SC-001 through SC-004 findings in `specs/009-media-download-cache/verification.md`: commands, dates, commit, fixture/platform/counts, exit codes, timings, negative side effects, diagnostics checks and limitations. Record untested controls including pending real-account steps as not verified. Resolve failed gates before proceeding; no exception is approved.
- [ ] T033 Obtain a current `.claude/agents/owner-judge.md` code review covering the committed implementation and evidence; record the verdict and reviewed commit in `specs/009-media-download-cache/verification.md`. No PR opening/merge on a stale or nonpassing review; follow constitution rules on `BLOCK`, `CONCERNS` and any owner-approved parking.
- [ ] T034 Before release and only with separate owner permission for each real-account operation, use the named reviewed binary and the manual sequence in `specs/009-media-download-cache/quickstart.md` to locate and recognize a received image, voice note and document. Verify cleanup separately as authorized and record redacted actions or mark each unrun action not verified in `specs/009-media-download-cache/verification.md`. If acceptance changes reviewed implementation, obtain a fresh code verdict before relying on it.

## Dependencies and Execution Order

```text
T001 -> T002/T003/T004 -> T005 -> T006 (design PASS)
     -> T007/T008/T009/T010/T011 -> T012 (foundation checkpoint)
     -> US1 T013-T021 -> US2 T022-T025 -> US3 T026-T029
     -> T030/T031 -> T032 -> T033 (code PASS) -> T034 (separate permissions)
```

T012 uses the storage/private primitives from T008-T009; other foundation workers must also be complete before Story 1. Story 2 extends Story 1's fill-and-publish path but needs no sweeps. Story 3 builds on hit validation and the journal but can seed entries directly for its independent acceptance. All story tests precede the corresponding implementation; integration and checkpoint tasks follow their implementation dependencies.

### Parallel Examples

| Story | Separate-file tasks after prerequisites |
| --- | --- |
| US1 | T013 MCP contract, T014 simulator transport, and T015 CLI pipe tests. |
| US2 | T022 guarded-tool concurrency/performance and T023 cache integrity tests. |
| US3 | T026 cache scheduler and T027 command-level retention tests. |

## Implementation Strategy

1. Complete the scratch feasibility and owner design gates, then the shared foundation. Do not run `/speckit-implement` while either gate is open.
2. Deliver and validate US1 as the synthetic MVP: opt-in, four supported attachment kinds, private verified publication and gated failures. This checkpoint is not release approval.
3. Add and independently validate US2 offline reuse and US3 bounded optional retention in order. Complete cross-cutting evidence and reviews; a real-account action always requires separate authorization.
