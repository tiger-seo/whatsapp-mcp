# Quickstart: Validate Media Download and Cache

This guide is for the implemented feature. Phase 1 supplies scenarios, not an implementation verdict. Use Go 1.27.4, `CGO_ENABLED=0`, a native supported filesystem, and temporary private directories. Do not point the harness at a saved WhatsApp session. No converter or real account is needed.

## Run Synthetic Checks

From the repository root in Git Bash or a POSIX shell:

```sh
export CGO_ENABLED=0
go test -list 'Test.*(Download|MediaCache|Retention)' ./internal/config ./internal/private ./internal/store ./internal/media ./internal/mcp ./internal/wa ./cmd/whatsapp-mcp
go test -count=1 -run 'Test.*(Download|MediaCache|Retention)' ./internal/config ./internal/private ./internal/store ./internal/media ./internal/mcp ./internal/wa ./cmd/whatsapp-mcp
go test ./... -count=1 -timeout 30m
go vet ./...
go mod verify
gofmt -l .
```

The list must show feature tests covering the scenarios below, not just packages that report no matching tests. The harness creates its own temporary SQLite database, injects a fake account port for guarded SDK and native stdio tests, and uses the simulator for the pinned transport. Full suite and vet must pass; `gofmt -l` prints nothing. Run the existing CI build matrix and vulnerability check. Repeat native filesystem cases on Windows, Linux and macOS; a cross-build does not count.

| Scenario | Fixture and action | Expected evidence |
| --- | --- | --- |
| SC-001: Retrieve | Seed synthetic image, video, voice note and document with known bytes; opt in, call via in-memory MCP and exercise native stdio wiring. | Four absolute private paths, each file byte-for-byte correct. Structured/text agree, stdout contains only protocol, and no converter, send or recovery is invoked. |
| SC-002: Reuse | Warm one 1 MiB entry, let startup maintenance finish, and use an injected scheduler clock to keep maintenance not due for the 20 timed hits. Retire the fake session for the last 10. Separately use equal message IDs in two chats and overlap same-key requests. | Same path for all 20, zero remote fetches after warmup, at least 19 hits in <=1 s. Distinct chats map to distinct bytes. Concurrent admission never starts a second fetch while the slot is busy; a retry hits the complete file. |
| SC-003: Retain | Inject a clock; seed just under, exactly at and above 24 h, unrelated files and enough rows for a second batch. Repeat with retention zero and downloads closed. | Startup and continuing sweeps remove only verified expired entries; zero deletes for age with zero days. Hits do not refresh age. Requests cannot reuse an expired entry before a sweep. Independent maintenance still runs when downloads are denied. |
| SC-004: Deny and bound | Run settings precedence/invalid startup cases, tool schema/authorization denials, malformed metadata and destination fixtures, oversize/stalled/bad-auth transfers, corruption, capacity and low disk, cancellation, retirement, and sealed shutdown. | Follow the exact [budget boundaries](plan.md#resource-budgets) and [tool errors](contracts/download-media.md#tool-errors). No unauthorized fetch, credential/path disclosure, partial success or unrelated change; next valid admissible request works. Lock release follows drain. |
| SC-004: Private and durable | Inject crashes between [state transitions](data-model.md#state-transitions), including during recovery; use native ACLs/modes, links, alias substitutions, non-regular targets and identity/marker mismatches inside test roots. | No unsafe dereference, deletion or overwrite. Recovery respects its own deadline and read budget; ambiguous objects remain with actionable diagnostics. An occupied recovery slot yields `busy`; an admitted request blocked by persistent local state yields `local_io`. Record native platforms, filesystem types, and limitations. |
| SC-004: Replacement and quota recovery | Inject a second message change and commit failures around both replacement moves. Fill the cache with age retention off, stop the synthetic process, remove selected complete fixture files, and restart. | The previous attachment and timestamp survive an uncommitted replacement; a committed replacement returns only the new file. Confirmed-absent rows release their quota even when never requested again. Present files and unrelated data stay intact. Check logical and native allocation ceilings independently. |
| SC-004: Maintenance and boundary refusals | Keep admitted requests arriving across multiple due batches; also issue a warm hit while maintenance is active or reserved. Exercise aggregate transfer and response-header limits, non-identity responses, and nonprivate-path fixtures. | Maintenance progresses, the contending hit returns `busy` before lookup or fetch, and the next valid admitted call succeeds. Permission refusals give a safely templated corrective command without modifying the path. |

## Separately Authorized Manual Check

Only after explicit permission **for each real-account step** and review clearance, build the named commit (`go build -o <scratch-binary> ./cmd/whatsapp-mcp`, replacing the placeholder with a path in an existing private scratch parent). Use a fresh private data directory under `D:\tmp` on Windows, follow the existing pairing and stdio policy, and enable `media_download_enabled` per the [contract](contracts/download-media.md#availability-and-startup-settings). Record planned state changes before starting. With separate permission for each download, request a known received image, voice note and document. The operator checks that each returned path identifies the intended attachment. Do not initiate pairing, reconnect, unlink or remove data automatically. Follow the [real-account cleanup procedure](../../AGENTS.md#real-whatsapp-account): the user unlinks the test device before the private test directory is deleted with separate authorization.

Record commands, commit, UTC date, platform/filesystem, counts, exit codes, timing and observable side effects in `verification.md`. Redact account data and download metadata. Mark unrun acceptance steps and unsupported controls **not verified**. If cleanup is outstanding, record it separately and leave the run open until unlinking and directory removal are recorded.
