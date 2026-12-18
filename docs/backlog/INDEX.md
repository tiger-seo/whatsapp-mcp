# Backlog index

Proposals and deferred work, one file per item. The file name starts with the feature that raised the item. Keep
this table in step with the files: add a row for each new item, and update its status when the item's status line
changes.

| Item | Created | Status | Review trigger |
| --- | --- | --- | --- |
| [Upstream receive-resource bounds](003-whatsmeow-receive-resource-bounds.md) | 2026-11-02 | Closed 2026-11-13; fork `tiger-seo/whatsmeow@9209108` pinned, E003-RX-01 retired | – |
| [Heavy store test wall-clock limit](003-heavy-test-wall-clock-limit.md) | 2026-11-07 | Open; cause not identified | Next nightly `heavy` failure, or before a release |
| [Offline recovery prompt usability](003-offline-recovery-prompt-usability.md) | 2026-11-07 | Open; not started | Before the first release |
| [The pinned whatsmeow can drop the post-pair restart request](004-whatsmeow-lost-restart-request.md) | 2026-11-10 | Open; known limitation of feature 004, fix proposed upstream (tulir/whatsmeow#1337) and carried by the pinned fork since 2026-11-13 | When #1337 is merged or rejected, on the next pin change, or a real `pair` that ends incomplete after the phone confirmed |
| [`pair` can wait without a bound after a refused early 515](004-pair-wait-after-refused-515.md) | 2026-11-10 | Open; found by code reading, not reproduced | Before the first release, or when `pair` or `waitSavedConnection` changes |
| [Library maps that grow per account or group](005-whatsmeow-per-account-maps.md) | 2026-11-13 | Accepted by the owner; not bounded | On a pin change, a memory incident, or before a release for accounts with very many contacts or groups |
| [Let `pair` receive the initial history](005-pair-initial-history-wait.md) | 2026-11-13 | Deferred by the owner; gap accepted for feature 005 | A real `pair` whose initial history is mostly incomplete, or before the first release |
| [Store admission pressure can stop ingest](005-store-busy-stops-ingest.md) | 2026-11-13 | Addressed for feature 006 chat/contact reads; ordinary write `ErrBusy` still terminal | A new store reader, an admission-policy change, or an `ingest_failed` with class `busy` |
| [`serve` and `stdio` keep waiting after a device storage fault](005-device-fault-command-wait.md) | 2026-11-13 | Fixed for `stdio`; open for `serve` | A change to `serve` lifecycle, or a real run that stays up after a fault |
| [Recover "unavailable" placeholder messages from the phone](005-placeholder-phone-request.md) | 2026-11-13 | Deferred by the owner; placeholders counted, not recovered. Reviewed 2026-11-27 when F01 was decided for sending: still awaiting the owner's decision | A high `unavailable` count in a real run, or before the first release |
| [Configurable access restrictions for MCP reads](006-configurable-read-access.md) | 2026-11-17 | Deferred for research by the owner; not part of feature 006 | Before proposing configurable read restrictions or expanding the local single-owner read policy to shared/remote use |
| [MCP login-status and pairing-QR tools](006-mcp-login-tools.md) | 2026-11-17 | Deferred by the owner; not part of feature 006 | Before proposing MCP login/pairing support, or before first-release acceptance to decide whether these tools remain deferred |
| [Message search over large histories exceeds the store deadline on macOS](007-message-search-page-reads.md) | 2026-11-26 | Open; deferred. Owner set the macOS guarantee at 100,000 messages; Intel Macs unverified | A report of search or context timeouts, before the first release, or before claiming Intel macOS support |
| [A tool call sent right after a reply can be refused as busy](007-tool-slot-after-reply.md) | 2026-11-27 | Open; accepted contract behaviour | A client report of unexpected `busy` answers, or before the first release |
| [A read the store preempts reports `cancelled`](007-preempted-read-reports-cancelled.md) | 2026-11-27 | Open; found in design review | A change to tool admission or preemption, or before the first release |
| [`send_allowed_dirs` does not bind an agent that can reach the file system](008-send-dirs-allowlist-not-a-boundary.md) | 2026-11-28 | Owner decision recorded: keep the setting and document its limits | Before the first release that offers sending |
| [The offline stdio read test does not retry a `busy` reply](008-stdio-offline-read-busy.md) | 2026-12-01 | Open; reproduced, test gap | Next failure, a change to tool admission, or before the first release |
| [A burst of refused calls can overflow the diagnostics queue and close the session](008-rapid-send-diagnostic-overflow.md) | 2026-12-01 | Open; likely cause reproduced, decision pending | Next failure, a session closing after refused calls, or before the next tagged release that includes `serve` |
| [The send audit test counts the records of its own `busy` retries](008-send-audit-count-busy-retry.md) | 2026-12-01 | Closed 2026-12-01; test fixed in `78fb562` | – |
| [The per-contact memory test fails on a 50 ms limit in ordinary CI](008-per-contact-listing-time-limit.md) | 2026-12-01 | Open; cause not identified | Next failure, or before a release |
| [The real write-ahead log drain test races the reader's deadline](009-wal-drain-test-deadline-race.md) | 2026-12-01 | Open; reproduced, test race | Next failure, a change to the read deadline or log guard, or before the first release |
| [A failed media download does not say why](009-download-failure-reason.md) | 2026-12-04 | Open; proposed after an unexplained real-account failure | Another unexplained `attachment_unavailable`, a failed download of a recent attachment, or before the first release |
| [A download does not tell the client what kind of file it is](009-download-media-type.md) | 2026-12-04 | Open; proposed after an agent renamed a cached file | A change to the `download_media` result or description, another changed cache file, or before the first release |
| [The ingest pressure test failed once on Linux](009-ingest-pressure-test-flake.md) | 2026-12-04 | Open; failed once, cause not established | Next failure, a change to tool admission, or before the first release |
| [A second client session cannot use WhatsApp while the first one runs](009-second-stdio-session-lock.md) | 2026-12-04 | Open; follows from the single-owner design | Planning an MCP endpoint for `serve`, another `lock_held` report, or before the first release |
| [A local process can take every connection of the daemon](010-connection-exhaustion.md) | 2026-12-18 | Open; accepted risk, design review | Before the next tagged release that includes `serve`, or a report of `serve` refusing connections |
