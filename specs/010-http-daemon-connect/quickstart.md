# Quickstart: Validating the HTTP Daemon and Shared Session

Validation guide for feature 010. Automated checks use synthetic data, `internal/wasim` and loopback listeners;
nothing here touches a real account. Behaviour is defined in the [endpoint contract](contracts/http-endpoint.md),
the [command contract](contracts/cli.md) and the [data model](data-model.md).

## Prerequisites

- Go toolchain from `go.mod`, `CGO_ENABLED=0`.
- Native Windows, Linux and macOS hosts or approved CI runners for the private-file, listener and pipe checks.
- For the optional manual run: a scratch data directory under `D:\tmp` (or a temporary directory elsewhere) and an
  MCP client that speaks Streamable HTTP with a custom header (for example n8n's MCP client node).

## Automated gates

```text
gofmt -l .
go vet ./...
go mod verify
go build ./cmd/whatsapp-mcp
go test ./internal/token ./internal/config ./internal/mcp ./cmd/whatsapp-mcp -count=1
go test ./... -count=1 -timeout 30m
for t in windows/amd64 linux/amd64 linux/arm64 darwin/amd64 darwin/arm64; do GOOS=${t%/*} GOARCH=${t#*/} go build -o /dev/null ./cmd/whatsapp-mcp; done
go run golang.org/x/vuln/cmd/govulncheck@v1.9.0 ./...
go vet ./internal/wa/testdata/cmd/session-check   # also test and build it
```

Record each command, date, count and exit code in `verification.md`.

## Scenarios and expected outcomes

| Scenario | Expected |
| --- | --- |
| Start `serve` on an empty data directory with the fake account | `http-token` created privately; one stderr line with `127.0.0.1:8000`; stdout empty. |
| SDK HTTP client with the token: `initialize`, `tools/list`, each tool | Twelve tools; results equal the same calls over embedded `stdio` on the same seed (SC-001). |
| Same calls without, or with a wrong, token; every method and path | `401`; no session, no tool run (SC-002). |
| `Origin` header or foreign `Host` | `403` before authentication. |
| Two `stdio --connect` harnesses and one HTTP client, 100 calls each | Zero `lock_held`; every call succeeds or answers `busy` (SC-003). |
| `--listen 0.0.0.0:8000`, port in use, unsafe token file | `serve` stops within 5 s naming the cause; the fake account sees no connection (SC-004). |
| Boundary tests for each budget in the plan | Over-limit request, connection or session refused or ended; the next valid call in another session succeeds (SC-005). |
| 20 reads via `--connect` versus direct | At least 19 within 1 s of the direct call (SC-006). |
| Search all captured output for the token value | Found only in `token`'s own stdout (SC-007). |
| `token --new` while `serve` runs; then after stopping it | First: `lock_held`, "stop `serve` first". Second: new value printed; after restart the old value gets `401`. |
| Device storage fault injected while `serve` runs | Orderly stop, exit 1. |

## Optional manual check (no real account needed)

1. `whatsapp-mcp serve --data-dir <scratch>` on an unpaired data directory (read tools work on the empty store;
   `serve` does not pair).
2. `whatsapp-mcp token --data-dir <scratch>` and configure an HTTP client with `Authorization: Bearer <token>` and
   `http://127.0.0.1:8000/mcp`; list tools and call `list_chats`.
3. Configure a stdio client with `whatsapp-mcp stdio --connect http://127.0.0.1:8000/mcp --data-dir <scratch>`;
   call `list_chats`.
4. Stop `serve` with Ctrl+C; both clients report the lost session. Delete the scratch directory.

Any step that pairs, connects or sends on a real account needs the owner's permission for that step, a fresh data
directory and the cleanup in AGENTS.md; record it in `verification.md` or mark it not verified.
