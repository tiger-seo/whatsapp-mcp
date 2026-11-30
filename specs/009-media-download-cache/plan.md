# Implementation Plan: Media Download and Cache

**Branch**: `009-media-download-cache` | **Date**: 2026-11-30 | **Spec**: [spec.md](spec.md)

**Input**: Feature 009 specification and the 2026-11-30 local opt-in decision in `docs/specification.md` §8.11.

**Feasibility gate**: required

## Summary

Add the local embedded stdio `download_media` tool. An owner-controlled startup opt-in gates both cache hits and misses. Use the existing SQLite message identity, a private indexed cache and an owner-admitted streaming adapter to the pinned WhatsApp client. Return only the verified file's absolute host path. Retention is independent of authorization, bounded, and disabled by default.

## Technical Context

**Language/Version**: Go 1.27, toolchain 1.27.4, `CGO_ENABLED=0`.

**Primary Dependencies**: Existing exact `go.mod` pins: go-sdk v1.8.0; whatsmeow fork `bedcf0185245`; modernc SQLite; `x/sys` for native private filesystem controls; existing TOML registry. No new dependency or pin change. [Research](research.md) resolves the integration choices.

**Storage**: One existing private SQLite database with an embedded cache-index migration; private files beneath `<data dir>/downloads/`. No write to chat history or second database.

**Testing**: Temporary SQLite, guarded SDK in-memory transport and native pipe tests, fake download port, `internal/wasim` for the pinned adapter and retirement, native filesystem tests. See [quickstart](quickstart.md).

**Target Platform**: Windows/amd64, Linux/amd64 and arm64, Darwin/amd64 and arm64. Test filesystem controls on native Windows, Linux and macOS; do not infer results for untested OS/architecture/filesystem combinations.

**Project Type**: Existing single Go CLI/MCP binary, one local tool and two startup settings.

**Performance Goals**: At least 19 of 20 isolated 1 MiB verified hits in <=1 s, all same path, zero retrievals including 10 offline hits. Stream misses with fixed-size buffers; never buffer the whole media.

**Constraints**: No account workflow or remote tool expansion, arbitrary destinations, converters, implicit eviction, or exceptions. Existing store, transport and quiet-stop bounds remain intact.

**Scale/Scope**: Image, video, audio/voice note and document for a single local account; see fixed budgets below.

## Constitution Check

*Pre-research gate: scope conforms to Principles I–X; Phase 0 is authorized to choose bounded designs, not waive controls. Post-design gate: no design violation or exception identified; runtime proof and owner verdict are pending and mandatory.*

| Principle | Post-design check |
| --- | --- |
| I | Spec §8 and owner local opt-in control behavior; D1–D18 unchanged. Preserve composite identity and avoid historical cache mix-ups and success-shaped errors. |
| II | Same pure-Go binary and module; verify all five target builds. |
| III | One lock and one SQLite database with embedded migration; absolute private cache; drain before closing storage or releasing ownership. |
| IV | Protocol-only stdout, existing stderr logger, fixed categories and no attachment secrets or raw library errors. |
| V | Strict input and destination policy, native private-handle operations, measured actual-use bounds and fail-closed admission. No receive-resource exception; no changes to HTTP bearer, outbound send allow-list or dependency security checks. |
| VI | Fake ports, temporary SQLite, guarded SDK transport, native pipe/ACL cases and simulator; run gofmt, vet and tests. |
| VII | Required snake_case IDs, no input defaults, explicit schemas, structured and text results, typed tool errors. Existing list/time contracts unchanged. |
| VIII | Synthetic automated tests exclusively; separate authorization and evidence for each manual account action. |
| IX | One narrow service and one port; reuse existing capabilities and dependencies; no remote transport, account recovery or old cache import. |
| X | F01 local policy enforced before lookup; F03 and F05 private cache/identity; F06 inert bytes; F09/F10 bounded retrieval, work and shutdown; F11/F12 redaction and retention; F15 pins/quality gates unchanged. F02/remote exposure belongs to 010; webhook and release assurances remain with 011/012. No affected High finding deferred; only this feature's scope is addressed. Record dated test evidence, limitations and owner reviews in `verification.md` in later phases. |

## Project Structure

```text
specs/009-media-download-cache/
  spec.md
  plan.md
  research.md
  data-model.md
  contracts/download-media.md
  quickstart.md
```

`tasks.md`, `feasibility.md` and `verification.md` are subsequent artifacts, not outputs of this command.

```text
cmd/whatsapp-mcp/           # embedded stdio wiring, process drain and native pipe tests
internal/config/           # registered startup settings and precedence
internal/mcp/              # local registration, transport admission, schema and result
internal/media/            # cache admission, validation, publishing and retention
internal/media/downloadapi/ # narrow fakeable port types; no client dependency
internal/private/          # native private directory/file operations
internal/store/            # message snapshot and cache-index migration/facade
internal/wa/               # generation admission, pinned adapter and HTTP policy
internal/wasim/            # synthetic account/service fixtures
```

**Structure Decision**: Follow the existing stdio/send layering without giving MCP handlers the owner, a writable store, or filesystem access. `serve` and proxy registration are unchanged.

## Request and Lifecycle

1. Parse the required fields without echoing inputs; the service denies a disabled valid request before store/cache/session work. Acquire a nonwaiting cache slot. Resolve the exact message with `Store.MediaInfo`; a verified eligible hit does not need a session, URL, key or encrypted hash. The hit must match the current type and authenticated plaintext digest (and declared length if present). Use a fresh message association check before declaring success. Snapshot checks define which version a response represents, not a promise that later changes cannot happen.
2. On a miss, validate a nonzero bounded length, 32-byte key and both 32-byte hashes, type, and a <=4 KiB direct path. Ignore the stored absolute URL and MIME/filename for retrieval and naming. Accept only a single-slash service-relative path with the query needed by the pinned API. Parse once, reject control bytes, backslashes, fragments, dot segments, encoded separators in the path, malformed escapes, extra authority and reserved query-parameter collisions (`hash`, `mms-type`, `__wa-mms`). No raw input in diagnostics.
3. Admit only a connected, current, nonretiring generation. Carry a private context-scoped attachment policy through the existing fenced media client, routing only marked requests through an attachment-specific HTTPS transport. Use fresh HTTP/1.1 connections without reuse so implicit HTTP connection retries cannot bypass the attempt counter. The pinned client chooses service-advertised hosts; independently require a valid DNS hostname at or under `whatsapp.net` (label boundary), default TLS port, no user info or mismatched Host, normal certificate verification, no credentials, redirects, proxies or compression. Check both the final parsed destination and its correspondence to the validated source path before dial. Unrecognized CDN hosts fail closed; simulator fixtures use an approved hostname mapped to a local test listener, not a production allow-list override.
4. Reserve an entry and space; use the same private scratch handle throughout. Verify encrypted digest/MAC and plaintext digest through the pinned file API, then independently verify the resulting exact length and hash. Recheck source association against the current SQLite row at publish commit. The data model defines crash states, expiry and no-replace publication. A cancellation or retirement before commit prevents a ready entry; after a successful commit a response can still be lost, but only a complete verified entry may remain. No send-specific late-success exception.
5. Keep the owner lease through network, publication/abort and cleanup of a miss. Cache hits and maintenance also have a tracked app-lifetime lease. Retirement cancels generation work and never admits a stale generation. Shutdown seals admissions, stops maintenance, cancels operations, retains their accounting to actual return, and preserves work cancel → Disconnect → fence → storage barrier → library context ordering. A stalled operation cannot be detached to release the lock; unsafe or unproven drain keeps the existing fail-closed outcome.

### Resource Budgets

Sizes are binary. These are design limits for owner review, not measured device or WhatsApp service maxima. Just-over/exact/under tests use production constants; clocks, transport and disk probes may be injected.

| Resource | Limit and enforcement | Boundary evidence |
| --- | --- | --- |
| MCP inputs and work | Existing 64 KiB tool frame and one tool per session; at most 256 UTF-8 bytes per ID using store validators. One active process-wide cache/maintenance operation, zero queued; return `busy` under contention. | 256/257-byte IDs, unknown/duplicate inputs, simultaneous same/distinct keys and sweep; no second fetch while busy, retry hits the same path. |
| Plaintext and staging | 1 byte to 15 MiB plaintext. Expected encrypted file body `16 * (floor(plaintext/16) + 1) + 10` (CBC with padding plus MAC). Single staging file <=16 MiB. Bound actual read/write offsets and in-place expansion, no decompression/render. | Min/max exact and cap+1, absent/misleading sizes, trailing/short bodies, bad MAC and same-size plaintext corruption; no ready entry. |
| Transfer | At most 3 dispatched attachment GETs, each <=10 s and <=16 MiB actual body including an overflow probe; cumulative body <=48 MiB, response headers <=64 KiB per attempt, no non-identity encodings. Count across retries/hosts; reject late attempts before dial, reset the stage on admission to each GET, require one successful exact body. Keep history and upload limits unchanged. | Chunked and declared oversize, stalled body, many hosts/retries, non-identity coding, no hosts, bad destination and redirect. Show no forbidden dial, no fourth GET and no byte-cap bypass. |
| Time | 60 s from MCP admission for the work, 65 s for guard including response; stop admission and check deadline at each I/O and publication boundary. No indefinite application retry. | Fake clock, slow socket/SQLite/response and retirement at each state. Actual drain remains tracked even if an OS call returns late. |
| Memory | One operation, at most 256 KiB in application-owned media copy/verification buffers; use <=32 KiB I/O chunks. Permit <=8 MiB incremental live Go heap for the feature path (excluding pre-existing runtime/store resources), verified from the pin's bounded buffers, HTTP headers and native streaming; not a Go process heap limit. | Allocation profile and live-heap tests with repeated tiny/max transfers and failed retries; no size-proportional buffering or goroutine growth. |
| Retained disk | <=1 GiB verified/pending retained logical bytes and <=1,024 indexed entries; one extra <=16 MiB stage, never a second stage. Reserve declared bytes and one entry transactionally before creation. Fresh free-space check before reserving and before writes (at most 32 KiB apart), require 512 MiB store headroom plus advertised remaining media/cache work, with 1 MiB additional metadata/allocation margin; keep existing SQLite heap/WAL/disk guards. Unknown files are never rewritten or unlinked; an unexplained stage blocks new fills. | Exact/over byte and count caps, no LRU, same volume, low disk/ENOSPC, unrelated file, remains safe after restart at each crash point. Free-space checks cannot reserve space against external processes. |
| Maintenance | One fixed staging recovery check; at most 16 ordered index rows or 2 s per batch, 16 MiB actual media verification reads per batch, whichever stops it first. Start first batch before accepting requests; continue unfinished passes on 5 s ticks and start a fresh pass every 5 min after completion. Yield to calls between batches; no unbounded directory scan. | Injected clock and >1 batch, denied download with retention on, cleanup I/O error, expiration between sweeps, retry after temporary contention; cursor must progress with one max-sized file. |

A budget denial never modifies a valid existing download or unrelated file. Expired or unsafe files are not successful hits. A full cache with retention off requires operator action; errors explain this without leaking paths or keys.

## Feasibility and Review Gates

Before implementation, commit a `feasibility.md` marked Verified only after synthetic evidence demonstrates exact-pin streamed verification, destination confinement, retry accounting, contention/cancellation on service discovery, stop order and quiet-stop non-regression, allocation/transfer limits, and native safe create/rename/remove/recovery on the supported filesystem platforms. Demonstrate fail-closed behavior on unsupported or uncertain primitives. Test exact disk bounds and SQLite/cache interaction; demonstrate bounded startup and continuation. Record hosts and fixture coverage without claiming real-service compatibility. If any gate fails, stop and revise the design rather than changing a pin or accepting a gap implicitly. The owner-judge design PASS must cover the feasibility evidence and tasks before `/speckit-implement`; code PASS and native evidence precede PR/release. In `verification.md`, record unrun controls and real-account steps as not verified.

## Complexity Tracking

No constitutional deviations requested.
