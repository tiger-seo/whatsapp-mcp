# Implementation Plan: Media Download and Cache

**Branch**: `009-media-download-cache` | **Date**: 2026-11-30 | **Spec**: [spec.md](spec.md)

**Input**: Feature 009 specification and the 2026-11-30 local opt-in decision in `docs/specification.md` §8.11.

**Feasibility gate**: required

## Summary

Add the local embedded stdio `download_media` tool. An owner-controlled startup opt-in gates both cache hits and misses. Use the existing SQLite message identity, a private indexed cache and an owner-admitted streaming adapter to the pinned WhatsApp client. Return only the verified file's absolute host path. Retention is independent of authorization, bounded, and disabled by default.

## Technical Context

**Language/Version**: Go 1.27, toolchain 1.27.4, `CGO_ENABLED=0`.

**Primary Dependencies**: Existing exact `go.mod` pins: go-sdk v1.8.0; whatsmeow fork `dc20f32f0d24` (branch `whatsapp-mcp`), moved from `bedcf0185245` by owner decision on 2026-12-01 so that waiting for shared media discovery ends with the caller's context (see [feasibility](feasibility.md)); modernc SQLite; `x/sys` for native private filesystem controls; existing TOML registry. No new dependency. The added fork commit is outside the Fork Acceptance Contract's gated items, like the waiter cleanup listed there, and changes no acknowledgement, retry, history, reconnect or shutdown behaviour. [Research](research.md) resolves the integration choices.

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
| MCP inputs and work | Existing 64 KiB tool frame and one tool per session; at most 256 UTF-8 bytes per ID using store validators. One active process-wide cache/maintenance operation, zero queued requests; return `busy` for hits and misses when the slot is occupied or reserved for a due batch, before lookup. | 256/257-byte IDs, unknown/duplicate inputs, simultaneous same/distinct keys and a warmed hit contending with maintenance; no lookup, fetch or cache mutation on `busy`, retry hits the same path. |
| Plaintext and staging | 1 byte to 15 MiB plaintext. Expected encrypted file body `16 * (floor(plaintext/16) + 1) + 10` (CBC with padding plus MAC). Single staging file <=16 MiB. Bound actual read/write offsets and in-place expansion, no decompression/render. | Min/max exact and cap+1, absent/misleading sizes, trailing/short bodies, bad MAC and same-size plaintext corruption; no ready entry. |
| Transfer | At most 3 dispatched attachment GETs, each <=10 s and <=16 MiB actual body including an overflow probe; cumulative body <=48 MiB, response headers <=64 KiB per attempt, no non-identity encodings. Count across retries/hosts; reject late attempts before dial, reset the stage on admission to each GET, require one successful exact body. Keep history and upload limits unchanged. | Chunked and declared oversize, stalled body, many hosts/retries, non-identity coding, no hosts, bad destination and redirect. Show no forbidden dial, no fourth GET and no byte-cap bypass. |
| Time | 60 s from MCP admission for the work, 65 s for guard including response; stop admission and check deadline at each I/O and publication boundary. No indefinite application retry. | Fake clock, slow socket/SQLite/response and retirement at each state. Actual drain remains tracked even if an OS call returns late. |
| Memory | One operation, at most 256 KiB in application-owned media copy/verification buffers; use <=32 KiB I/O chunks. Permit <=8 MiB incremental live Go heap for the feature path (excluding pre-existing runtime/store resources), verified from the pin's bounded buffers, HTTP headers and native streaming; not a Go process heap limit. | Allocation profile and live-heap tests with repeated tiny/max transfers and failed retries; no size-proportional buffering or goroutine growth. |
| Retained disk | <=1 GiB verified/pending retained logical bytes, <=1,024 indexed entries, and one <=16 MiB staging file. Journal and charge both logical sizes during replacement, including the old file at the rollback name. Separately cap cache-attributable allocation at 2 GiB including reserved peak allocation, stage, rollback and ownership metadata. Retain the existing SQLite heap/WAL/disk guards. | Exact/over logical, allocated and count caps, quota recovery with retention off, low disk/ENOSPC, no unrelated writes/deletes, and crash recovery at every move and commit boundary. |
| Maintenance | For an existing cache, reconcile confirmed-absent rows regardless of retention. Enable file deletion for age only when retention is positive. Check fixed work slots and process at most 16 ordered index rows, 2 s or 16 MiB of actual verification reads per batch, whichever stops it first. Start a batch before serving; unfinished passes become due 5 s after the preceding batch, and fresh passes 5 min after pass completion. A due batch gets the next free slot ahead of downloads. | Injected clock and >1 batch, sustained competing calls, warmed-hit `busy`, full cache with retention off, cleanup I/O error and expiry between sweeps; cursor must progress with one max-sized file. |
| Startup journal recovery | Recover at most one interrupted fill or replacement involving up to two distinct objects, with a separate budget of 10 s and 32 MiB of actual cache-file reads per startup attempt. Check the deadline before each I/O and journal step, and cap verification reads before issuing them. An in-flight OS operation can return late; do not start more work or release ownership before it returns. | Exact/over read and time budgets, two maximum-sized objects, interruption during recovery itself, slot contention, and fail-closed restart without releasing unresolved charges. |

Reserve count, logical size and peak allocation before creating or growing an object. The native backend must show a conservative peak allocation bound on each enabled filesystem, including block rounding, data and ownership metadata, and temporary allocation during rewrite/rename. Check allocation through the verified handle and enforce the reserved bounds on growth; do not depend on sparse files, compression or deduplication saving space. Disable cache writes where the bound or measurement cannot be demonstrated. By owner decision on 2026-12-01 cache writes are enabled only on NTFS (Windows), ext4 (Linux) and APFS (macOS); any other filesystem is refused with `local_io` before reservation and stage creation. The 2 GiB ceiling covers cache-attributable allocation, not unrelated writes or filesystem-wide bookkeeping. Separately require fresh free space of at least 512 MiB plus bounded remaining allocation and a 1 MiB supplemental margin, before reservation and before writes (at most 32 KiB apart). A free-space check is not a guarantee against external writers; fail closed on a failed probe or `ENOSPC`.

Check the maintenance deadline under the admission lock on both acquisition and release, and latch a due batch even if a download is active. Once latched, no new download can take the next free slot; wake the worker to run one bounded batch, then clear the latch and set the next deadline. There is no queue of callers or maintenance ticks. Leave an unstarted row for the next batch if its read budget will not fit. Report an entry-specific failure and advance past that row for this pass so it cannot starve later rows; retry it on a later pass. Shutdown seals admissions and drains the active operation in the existing order.

The startup recovery attempt owns the same cache slot through actual return. Any hit or miss reaching admission while recovery holds it gets `busy`. If recovery cannot finish safely, retain the journal and charges, report the failure, and do not retry in a loop. Retry from the durable state on a subsequent startup after operator intervention as needed. Block new fills and hits for the unresolved key with `local_io` once the slot is free; other independently verified hits remain eligible. See the [data model](data-model.md#state-transitions).

A budget denial never modifies a valid existing download or unrelated file. Expired or unsafe files are not hits. For a full cache with retention off, document offline removal of selected cache files followed by bounded reconciliation; no automatic capacity eviction. Refusal of an existing nonprivate path includes an actionable platform-specific corrective command with a safely quoted placeholder, without running it or logging the private path.

## Feasibility and Review Gates

Before implementation, commit a `feasibility.md` marked Verified only after synthetic evidence demonstrates exact-pin streamed verification, destination confinement, retry accounting, contention/cancellation on service discovery, stop order and quiet-stop non-regression, allocation/transfer limits, and native safe create/rename/remove/recovery on the supported filesystem platforms. Demonstrate fail-closed behavior on unsupported or uncertain primitives. Demonstrate exact quota boundaries, bounded startup reads and continuation. By owner decision on 2026-12-01, these controls are proven by implementation tests instead of feasibility: retirement during an attachment transfer (T014, T018), failed-retry live heap (T014), refusal of an unsupported marker primitive (T009), recovery replay with native identity and markers and the startup deadline while an I/O call is blocked (T012), real `ENOSPC` admission (T011), joint store and cache accounting (T011, T021) and production maintenance cadence (T021). The owner also accepted three limits that no gate claims: power-loss durability; a same-user process racing a Unix unlink; and allocation inside a single filesystem call or metadata the handle query does not count. [Feasibility](feasibility.md#gate-close-out) records the disposition of each control. Record hosts and fixture coverage without claiming real-service compatibility. If any gate fails, stop and revise the design rather than changing a pin or accepting a gap implicitly. The owner-judge design PASS must cover the feasibility evidence and tasks before `/speckit-implement`; code PASS and native evidence precede PR/release. In `verification.md`, record unrun controls and real-account steps as not verified.

Retain the synthetic harness sources and fixtures under `specs/009-media-download-cache/testdata/feasibility/` so explicit `go test` commands run inside this module, can reuse `internal/wasim`, and do not add production packages to normal builds. Run platform probes from the same committed source revision on native Windows, Linux, and macOS checkouts (local hosts or approved native CI runners); WSL2 and cross-builds are not native evidence. In `feasibility.md`, record the source commit, exact rerun commands, native OS/architecture/filesystem and any runner IDs. The design review uses the committed feature directory with this evidence and the harness source, not the working tree.

## Complexity Tracking

No constitutional deviations requested.
