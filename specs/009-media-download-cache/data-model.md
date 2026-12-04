# Data Model: Media Download and Cache

## Stored Message

The existing SQLite row keyed by canonical `chat_jid` and `id` owns the attachment metadata. `Store.MediaInfo` exposes a single snapshot of the identity, type, direct path, media key, plaintext and encrypted hashes, and optional plaintext length. The existing message validators apply; there is no fallback lookup by ID. Only image, video, audio (voice notes use audio), and document are supported. A missing row, non-media row, or incomplete retrieval metadata is not a cache hit by itself.

Key, encrypted hash, and source locator are required for a miss, not for reuse of already verified plaintext. The current row must supply a valid plaintext hash for either case; a present current length must match on a hit. Use the exact row, not a retained independent record of authorization. Do not migrate or reassign cache entries when LID chats merge. No ingest, chat deletion, or source-media change is made by this feature.

## Cache Entry and Stage

An embedded migration introduces a bounded cache index in the existing private SQLite database. There is no cascading delete from messages: the cache index remains the ownership record for later cleanup even if the message changes or disappears.

| Field | Rule |
| --- | --- |
| Composite key | Canonical chat JID, message ID and supported media type; unique. |
| Path | Derived, not supplied or trusted from SQLite. Lowercase SHA-256 of versioned, length-prefixed key fields plus a fixed `.bin` suffix, under the verified downloads root. Check index uniqueness and fail closed on a digest/path collision, never overwrite. The suffix does not assert a file format. |
| Content | Verified plaintext count and SHA-256. A pending entry records the expected values. No media key, encrypted hash, URL, or sender filename in the index. Record the conservative allocation charges separately from logical byte counts. |
| Ownership | Root and stable native file identity plus a fresh random ownership marker bound to the object, not just its basename or timestamp. Persist the marker on the file using native protected metadata (xattr on supported Unix filesystems; native file metadata/stream on supported Windows filesystems), then durably record it in the row. Unsupported or ambiguous identity/marker behavior fails closed. |
| State and time | `reserved`, `staged`, `verified`, `ready`, or `removing`; only `ready` has a successful-cache UTC instant (RFC 3339 if rendered). Never update this instant on access. |

The directory uses one fixed reserved stage name; exclusive create, no follow, same volume as final. Safe stage creation without a matching journal (for example a crash between creation and journaling identity) is not inferred from the name. Leave such a file untouched, report the issue, and block new fills until the owner has resolved it with the server stopped. A valid existing hit need not use the stage.

## State Transitions

| Transition | Requirements and recovery |
| --- | --- |
| Absent to `reserved` | Transactionally reserve count and declared bytes before creation, with one active cache slot. On crash, release only if both names are absent; an unexplained conflict stays untouched and blocks unsafe reuse. |
| `reserved` to `staged` | Exclusively create a private regular single-link stage, prove ownership on the open object and durably journal identity. After interruption, reclaim only a matching private stage; otherwise report and retain the reservation until reconciled. |
| `staged` to `verified` | Verify transfer, plaintext, current deadline and lease; flush stage and ownership metadata. Record that this stage may now exist at the final name. No success in either state. |
| `verified` to `ready` | Atomically move the verified stage to its deterministic name without replacing anything. Establish required directory/file durability on the platform, confirm identity, and commit `ready` and successful-cache time after checking the current message association in the same store transaction. A crash between rename and commit leaves no hit. Recovery removes a proven matching stage or verified final orphan; never blindly promotes it or deletes a conflicting object. If both names resolve to files, refuse ambiguous cleanup. |
| `ready` to `ready` (hit) | Validate root and the actual open regular file, privacy, single link, identity, age, current message association and actual plaintext hash/length. Recheck the name binding at validation completion. No touch of age or upstream access. A complete file with irreconcilable identity or digest is refused, not replaced by the tool. |
| `ready` to `removing` to absent | Journal intent, verify eligibility, exact identity and indexed digest, remove only the confirmed cache file, establish removal durability, then drop the row and release quota. After a crash, an absent file permits row removal; retry or report safely on a present file. A missing file releases its row only after checking absence in the pinned root. If proof fails, do not delete or release a charge for an existing unexplained object. |

If valid current metadata identifies different plaintext under the same key, treat the old complete entry as stale, not as a hit. A transport-only change does not trigger replacement. Verify both files and recheck the current row, then durably journal both identities, both charges, and the old ready metadata. Move the old file to one fixed, private rollback name and the verified stage to the final name, using no-replace moves and the same handle and durability checks. This replacement journal, rather than the single-file transition above, accounts for the two known objects. Until the commit outcome is known neither copy can be returned for that key. Commit the new `ready` record and the journal outcome together, only after verifying the final binding and revalidating the current message in the committing transaction.

The committed journal outcome governs recovery. On failure, cancellation, or restart before a successful commit, remove only the positively identified new artifact and restore the old file and original timestamp, without replacing a conflicting object. If recovery cannot safely restore it, preserve the old bytes at the rollback name, keep both charges while applicable, block new fills, and report the problem. After a confirmed commit, only the new file is eligible to hit; the verified rollback copy can be removed and its charge released after durable removal. A cleanup failure does not undo a successful commit and leaves the rollback charge in place. No new fill may use the fixed work names until recovery clears them. Test a second message change that makes the old file current again, and failures or crashes on both sides of the commit.

The fixed stage and rollback names and single cache slot permit one interrupted fill or replacement, with at most two distinct owned objects. An interrupted recovery re-enters from durable journal state without treating a name as proof or releasing a charge early. The [startup recovery budget and shared slot](plan.md#resource-budgets) apply to this recovery, separately from indexed maintenance. If the commit outcome remains unresolved, hits for that key are blocked; independently verified hits for other keys do not need the work names.

Use directory-relative native operations on pinned private roots and verify the same handle for privacy and identity. The private directory must exclude writers outside the trusted owner/administrative boundary; no path-only check followed by an unconfined mutation. Evaluate no-replace rename and safe removal of the exact object on native Linux, Darwin and Windows (including reparse points and ACLs). Validate root binding before returning the absolute path; no guarantee is possible after return against same-user/privileged replacement or later authorized cleanup.

## Retention Policy

`media_retention_days` is independent of `media_download_enabled` and quota. `0` disables age deletion. For a positive whole number, expiry is at `cached_at + days * 24h`, inclusive, using UTC. A clock earlier than `cached_at` does not cause premature eviction. Hits check expiry before returning as well as maintenance checking at sweep time. An expired entry that cannot safely be removed cannot be served or overwritten. A fresh authorized fill may follow safe deletion if the source is still available. Maintenance uses bounded indexed batches with an in-memory ordered cursor; restart begins a fresh pass. Age sweeps never delete unrelated files, chat records, downstream copies, or unknown legacy media.

When a cache index exists, the same bounded pass checks final-name absence even with downloads and age retention off. Release a `ready` row and its charges only on confirmed absence relative to the still-verified root and with no unresolved ownership journal for that row. An inaccessible path, link, or attribution conflict is not absence. With age retention off, a present `ready` file is never removed by the pass. This lets an operator reclaim quota by removing selected cache files while the app is stopped, without editing SQLite.
