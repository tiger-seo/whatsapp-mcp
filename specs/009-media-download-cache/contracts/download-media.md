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
| `connection_unavailable` | A miss needs the existing authorized session; the tool does not start or recover it. |
| `attachment_unavailable` | The service does not currently provide the attachment; no phone re-request. |
| `verification_failed` | The transfer or cached file failed identity, length, hash or authentication verification. |
| `capacity_exceeded` | Media, transfer, cache or disk budget exceeded; expired entries are the only age-eviction candidates. |
| `local_io` | Cache/store or permission failure; unsafe paths are refused and the operator receives platform-specific remediation guidance, using the configured data directory as a placeholder when appropriate. |
| `busy` | Admission is occupied; retry later. |
| `cancelled`, `deadline_exceeded` | Work did not produce a reply within its lifetime. A closed client or severed pipe may receive no response. |

If a message changes during retrieval, do not publish against the old association; return a sanitized retryable error (`invalid_media_info` for obsolete metadata or `message_not_found` for a missing row). A transport failure after a verified commit can lose the response but must never leave a partial hit. Logs identify operation and outcome only, on stderr. See [budgets](../plan.md#resource-budgets) and [state transitions](../data-model.md#state-transitions).
