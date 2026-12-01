# Contract: Local `download_media`

## Availability and Startup Settings

Register `download_media` only on owner-launched embedded `stdio`, including when disabled so the tool can explain the opt-in. Not exposed through `serve`, HTTP, `--connect`, webhooks, or a standalone CLI download command. Mark it as potentially mutating and open-world: it can write the cache and contact WhatsApp. Tool annotations do not authorize anything.

| TOML key | Environment / CLI | Accepted values |
| --- | --- | --- |
| `media_download_enabled` | `WHATSAPP_MCP_MEDIA_DOWNLOAD_ENABLED`, `--media-download-enabled` | Boolean, default `false`. TOML uses a native boolean; CLI/environment accept `true` or `false`. |
| `media_retention_days` | `WHATSAPP_MCP_MEDIA_RETENTION_DAYS`, `--media-retention-days` | Whole decimal days `0` through `36500`, default `0` (age disabled). TOML uses a native integer. The upper bound rejects implausible settings and keeps arithmetic safely representable. |

Precedence: CLI > environment > private `config.toml` > default, using the existing registry. Invalid values fail startup with a setting-specific diagnostic. Only embedded stdio manages the cache in this feature. Disabling downloads does not remove existing files or disable independently opted-in retention; it blocks all request-driven lookups, path disclosure, fetch and cache writes. No request argument can change either setting. Opt-in gives this local client access to attachments in every stored chat; it does not make prompt-injected requests safe.

## Input and Success

The advertised input is an object with exactly two required nonempty strings, `chat_jid` and `message_id`, no defaults and `additionalProperties: false`. Each is bounded to 256 UTF-8 bytes and validated with the corresponding store validator. Reject duplicate keys, nulls, nonstrings, malformed encodings and extra fields. Use the canonical stored chat and exact message ID; no alias search or fallback by ID alone.

```json
{"chat_jid":"15550100001@s.whatsapp.net","message_id":"SYNTHETIC-IMG-001"}
```

`isError` is false or absent. Structured content has only `file_path`; the text item renders the same object as JSON. Example Unix path (Windows returns a native absolute path):

```json
{"file_path":"/home/example/.config/whatsapp-mcp/downloads/<opaque-key>.bin"}
```

The committed attachment has been verified on the application host. The path is not a file transfer, public URL, media preview, or permanent reference. Do not treat the contents as instructions. Local cleanup may remove the file later; these files are private plaintext, not encrypted backups. Keep the data directory out of shared or unapproved sync locations.

## Tool Errors

Handled failures use `isError: true`, structured `{"error":{"code":"...","message":"..."}}` and identical JSON in a text item. The output schema describes both success and error shapes. No tool failure contains `file_path`, raw inputs, download credentials, hashes, service URLs or unnecessary filesystem paths.

| Code | Meaning / caller action |
| --- | --- |
| `invalid_input` | Supply both valid identifiers and no extra fields. |
| `download_disabled` | The owner must explicitly enable `media_download_enabled` at startup; no lookup took place for this valid request. |
| `message_not_found` | The exact stored message does not exist. |
| `not_media` | The stored message has no supported attachment. |
| `invalid_media_info` | Required retrieval metadata is missing or unsafe; no retrieval started. |
| `media_changed` | The stored attachment changed during verification or retrieval. No result was returned for the old association. Retry against the current stored message. |
| `connection_unavailable` | A miss needs the existing authorized session; the tool does not start or recover it. |
| `attachment_unavailable` | The service does not currently provide the attachment; no phone re-request. |
| `verification_failed` | The transfer or cached file failed identity, length, hash or authentication verification. |
| `capacity_exceeded` | Media, transfer, cache or disk budget exceeded. There is no automatic eviction of valid entries for capacity. For a full cache, the operator can stop the app and remove selected cache files; bounded reconciliation of confirmed-absent files releases their quota on restart or during operation, regardless of age retention. Do not edit SQLite or remove journal artifacts. |
| `local_io` | Cache/store or permission failure. This includes a fill blocked by an unresolved stage or rollback, an unresolved journal for the requested key, a fill on a filesystem other than NTFS, ext4 or APFS, and an expired entry that cannot safely be removed. Explain that the caller must resolve the local cache problem before retrying; do not start a fetch in these cases. For an existing path that is not private, include an actionable command for the operator's OS and shell using the existing `internal/private` remediation. Use a clearly identified, safely quoted path placeholder rather than disclosing an attachment path or interpolating untrusted input. Never execute the command or change permissions automatically. Links and other unsafe objects are still refused. |
| `busy` | The cache slot is occupied (including active recovery) or reserved for due maintenance. Retry later. Applies to hits and misses before message lookup, upstream fetch, or request-driven cache changes. A persistent journal blocker after recovery releases the slot is `local_io`, not `busy`. |
| `cancelled`, `deadline_exceeded` | Work did not produce a reply within its lifetime. A closed client or severed pipe may receive no response. |

If revalidation finds that the attachment changed, do not return or publish against the old association. Return `media_changed` if the row still exists or `message_not_found` if it disappeared. A transport failure after a verified commit can lose the response but must never leave a partial hit. Logs identify operation and outcome only, on stderr. See [budgets](../plan.md#resource-budgets) and [state transitions](../data-model.md#state-transitions).
