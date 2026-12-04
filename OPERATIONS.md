# Operating whatsapp-mcp

This guide is for the person who runs `whatsapp-mcp`. It starts with storage, the part that holds your WhatsApp
session and your messages.

## Preparing a release

Run `./release.sh 0.1.0` from the repository to prepare a draft release from `origin/main`. For subsequent
releases use `./release.sh --patch` or `./release.sh --minor` to bump the latest stable release tag on `origin`.
Check the commit printed by the helper before confirming. The helper does not change your current branch;
it pushes only the confirmed tag. On Windows, run it with Git Bash or `sh release.sh`.

The tag triggers GitHub Actions to build the five platform archives and SHA-256 checksums. Check CI for the
tagged commit and complete the release acceptance checks before publishing the draft on GitHub.

## Storage

The session, message history and cache index live in one SQLite file, `whatsapp.db`, in the data directory. While the process
runs, SQLite also keeps `whatsapp.db-wal` and `whatsapp.db-shm` next to it. There is no other database. Sending
adds two directories there: `outbox`, where you place files to send, and `send-work`, which holds a private copy
of a file only while it is being sent (see [Sending](#sending-feature-008)). Downloaded attachments live in
`downloads` (see [Media downloads](#media-downloads-feature-009)).

### Files and privacy

| File | What it holds |
| --- | --- |
| `whatsapp.db` | The device credentials (noise, identity and signing keys, the advertised secret), contacts and LID mappings, chats, message text and captions, and the media keys needed to download media. |
| `whatsapp.db-wal` | Recent changes that are not yet merged into the main file. It holds the same kinds of data. |
| `whatsapp.db-shm` | An index over the log. It holds no message data. |

These files are private to the user running the binary: owner-only on Unix (mode 0600 inside a 0700
directory), and on Windows an access list limited to that user, SYSTEM and Administrators. **This is not
encryption at rest.** Anyone who can read the disk, a backup or a snapshot can read your credentials and messages.
Encrypt the disk or the backup destination if that matters to you.

Supported: a local disk. On Windows that means a local NTFS volume; a network path (`\\server\share`), a device
path (`\\?\`, `\\.\`), an alternate data stream and a mapped network drive are refused at startup. Network file
systems on Unix are not detected and are not supported: SQLite's locking is unreliable on them.

### Growth and retention

Messages are kept indefinitely. The database, its log and every backup grow with the history. Plan the disk for
it. When less than 256 MiB is free, the binary refuses to store new messages and chat updates until 512 MiB is
free again, and it deletes nothing to make room. The device store's own writes are not refused; they can fail
on a full disk.

### Backup

Back up only a quiesced database:

1. Stop the process and every other program that has the database open.
2. Confirm a clean close: there is no `whatsapp.db-wal`, or it has length 0.
3. If a log is left, copy the whole stopped file set together (`whatsapp.db`, `-wal` and `-shm`).
4. Copy into a private destination, a directory only you can reach.
5. Protect the backup like the live credentials: it holds them.

Copying only the main file while the process runs is unsupported and can produce a backup that is missing recent
commits or is damaged. Directory locks do not coordinate copies.

### Restore

Restore into a new private directory, offline, and check the copy with any SQLite shell (for example `sqlite3`)
before it replaces anything:

```sh
sqlite3 whatsapp.db "PRAGMA integrity_check"        # expect: ok
sqlite3 whatsapp.db "PRAGMA foreign_key_check"      # expect: no rows
sqlite3 whatsapp.db "SELECT * FROM mcp_version"
sqlite3 whatsapp.db "SELECT version, compat FROM whatsmeow_version"
```

Replace the live storage only after the checks pass, and keep the original until then. **A restored device store
must never connect beside the original:** two copies of one WhatsApp session can get the account banned. Checking
a restored copy against a live account, or re-pairing, needs a separate decision by you.

### Recovery after a failed upgrade

Startup upgrades the device schema first and then the message schema, one step at a time, and each step is one
transaction. If a step fails, the error names it and lists what completed, for example
`completed: device 16, messages 2`. Nothing is half-applied. Fix the cause (usually a full disk or a damaged
file) and start again with the same binary: it resumes from the last completed step. There is no downgrade. If
the file is damaged, restore it from a backup.

### Recovering from a refused start

The binary refuses to start rather than touch a file it cannot trust. It never deletes anything first. Each
refusal has a code; find yours:

- **`rollback_journal`**: `whatsapp.db-journal` is left over from an interrupted write. Stop everything, copy the
  whole file set to a private place, then open the database once with SQLite on the live file in the data
  directory, not on the copy:
  `sqlite3 whatsapp.db "PRAGMA integrity_check"`. If the journal holds an unfinished transaction, SQLite rolls it
  back. SQLite leaves an empty or zeroed journal where it is, because it is not "hot", so move any
  `whatsapp.db-journal` that is still there into the private copy. Then start again.
- **`orphan_sidecar`**: a `-wal`, `-shm` or `-journal` file is next to a missing or empty `whatsapp.db`. Move
  the sidecars to a private place and restore `whatsapp.db` from a backup. With no backup, keep the moved files and
  start fresh, which pairs a new device.
- **`schema_too_new`, `schema_invalid`, `not_database`**: the file was written by a newer binary, has damaged
  version metadata, or is not a database. Keep the files. Use the binary that wrote them, or restore from a
  backup.
- **`unsafe_artifact`, `not_private`, `unsupported_path`**: a file is a link, a hard link or not a regular file,
  was replaced while starting, is readable by other users, or the path is not a local one. Fix the ownership,
  access or path as the error's fix text says (for example `chmod 600 <file>`); the binary never changes the
  permissions of a file that exists.
- **`memory_limit_unavailable`**: the binary could not switch on SQLite's memory limit. It is a build or
  packaging defect, not a data problem: keep the files and use an official release.
- **`corrupt`**: an operation reached a damaged page. Stop, keep the whole file set, and follow "Restore" with
  `PRAGMA integrity_check` on a copy before deciding what to restore.

### Decommissioning

To retire an installation: stop the process, then list only this installation's database and sidecars, its logs and
its backups. Unlinking a file does not guarantee that the data is gone from an SSD, a snapshot or a backup, and
destroying keys works only as far as your storage supports it.

### Operator responsibilities

The binary does not do these for you: encrypting the disk or the backups, choosing where backups go and how long
they are kept, setting recovery-point and recovery-time objectives, and rehearsing a restore.

## WhatsApp connection, pairing and status (feature 003)

This section describes what the binary does today and what has and has not been checked. "Implemented" means
the code exists and its automated tests pass (Windows locally, and Linux, Windows and macOS runners in CI on every
push). "Verified" means checked against a real WhatsApp account or real hardware. **Three permitted runs have used a
real account, all on one account and one phone on Windows**: two pairings on 2026-11-06 (the first with the
post-pair reconnect refused, the second with it enabled) and on 2026-11-07 one full journey: a fresh link, an unsafe
restart refused, offline recovery, a live logout and the denial of a same-process re-pair (see `verification.md`).
Every other check below is simulated or local.

### Commands

| Command | What it does |
| --- | --- |
| `status` | Reports the local snapshot offline. It never connects, never contacts WhatsApp and creates no files. It prints four fields (`connected`, `logged_in`, `pairing_required`, `wa_version`); `connected` is always `false` offline, and `logged_in` means a saved identity exists locally, not that WhatsApp still accepts it. It fails with the holder's PID while another command owns the data directory, and with exit 1 and a warning when the store is marked unsafe or comes from an older schema. |
| `pair` | Opens one pairing window, draws the current QR code in the terminal and waits. It exits 0 only when the identity was saved and the connection was confirmed. After a fresh link whose stop check passed it prints "linked. The saved session can be reused." and the marker is clear; if the stop check failed it prints "linked. Offline recovery is required before the next run" with the failed category. |
| `stdio`, `serve` | Open the store and the owner. With a clean store and a saved identity they connect once at startup; with an unsafe store they exit 1 and tell you recovery is needed. After a passed quiet-stop check they can report "stopped. The saved session can be reused." (`stdio` may drop this ordinary message). A failed check exits 1 and reports "offline recovery required (<category>)" when stderr is writable. |

### Pairing

- One approved window covers any number of QR codes. A code lives for the earlier of the server's expiry and 60
  seconds, and is replaced automatically inside the same window. A code is at most 4 KiB.
- The window ends on success, on the final timeout, on `Ctrl+C` or a stop signal, on a
  failure, or on an unsupported flow (a passkey or phone-code request). **Pressing Enter does nothing**, and closed input (EOF) does not end the window: it never
  retries and never starts recovery.
- After a successful scan the server asks for a restart (stream error 515, seen about 0.6 s after the pair success on a real account). In `pair` only, the owner first retires the pairing client and checks that it left nothing running, and only then makes exactly one follow-up connection on a fresh client from the saved identity; the long-running commands never do. If that check fails, or the connection fails, stalls past 30 seconds or is cancelled, `pair` prints "linking could not be completed safely" and exits 1. The phone may show a failure message and list no device (observed once on a real account, see `verification.md`), or it may list a linked device; open Linked devices on the phone and remove any entry by hand before pairing again. Known limitation: if the server closes the pairing socket in the same instant as the restart request, the current WhatsApp library can lose the request; `pair` then waits 30 seconds and ends the same way (seen only in simulator tests on Linux, never on a real account; a fix is proposed upstream).
- After a final timeout, a failure or a cancel, `pair` exits 1. A device may be linked on the phone (check Linked
  devices), so the store stays unsafe (below). Do not just run `pair` again.
- The QR code appears only on the terminal that ran `pair`. It is never logged, never stored and never in an
  error message.
- Pairing success is not a complete sync. If repair is still pending (below), `pair` warns that some history may
  sync later.

### The unsafe marker

Any attempt to connect to WhatsApp (a startup connect, a pairing window, a failed or cancelled attempt) marks the
store **unsafe** while it runs. At an orderly stop the binary retires each client that attempted a connection: it
blocks the client's network and storage, then watches the process for the client library's goroutines. If none is
left, twice, 100 ms apart, within the approved time (1 s for an ordinary stop, 2 s for the pairing client before
the follow-up connection) and with no refused call, dropped event or late call, the check **passes** and the marker
is cleared, so the next start reuses the saved session. Any doubt fails the check and the marker stays unsafe; the
category is printed (`work_running`, `network_refused`, `storage_refused`, `call_refused`, `event_dropped`,
`stop_bound_exceeded`, `observation_incomplete`, `observation_error`) and the counts are in the
`quiet_stop_failed` event. A passed check logs `quiet_stop_passed`. The marker also stays unsafe after an unresolved
pairing, a storage fault, a failed logout cleanup, a kill or a second signal. While the marker is unsafe the binary
starts no connection and no QR window. Automatic reconnects are all denied: there are no startup retries, no 405
retry budget; the one exception is the single post-pair connection inside `pair`. A lost connection stays lost,
and after a failed check you must run offline recovery (below) and pair again.

The check counts library goroutines across the whole process. It is a strong signal, not a proof: it cannot see
work the library started outside its own packages, and its allow-list is empty.

What the categories mean in practice:

- `work_running`: a client-library goroutine was still alive at the deadline. One known cause was a library defect: a
  frame arriving after the client stopped reading could block the socket's read loop forever. It showed up mostly
  when the server ended the stream at the moment of the stop. The pinned library version (upstream commit `f1b7985`)
  fixes it. Any other cause is unknown and should be reported.
- `network_refused`: the retired client tried to open a new connection after its network was blocked. A write on a
  connection that the block already closed (for example the TLS close alert during teardown) is refused and sends
  nothing, but does not fail the check.
- `storage_refused`: the retired client's storage call was turned away or cancelled after the stop began. A read
  turned away after the storage block closed (for example the library's queued app-state fetches when a stop lands
  during a sync) changes nothing and does not fail the check.

A store from before this feature (schema 1 or 2) is treated as unsafe, not as clean, because its history is
unknown. A store whose marker is missing or malformed is refused.

### Offline recovery

Recovery is a separate, deliberate step that works on the local store only; this program never unlinks a device
on the phone and never connects.

1. Run `pair` from a real interactive terminal (on Windows a native console, not Git Bash or mintty; pipes and
   redirected input are refused).
2. Type `recover`. Read the text, and identify the exact account and linked device with your own evidence. A
   shared "Linux/Chrome" label, the time a device appeared or the lack of a local identity does not identify it.
3. Type `absent` if the matching entries are gone from the phone. If you cannot tell your entry apart, you may
   type `unlink`, then `authorize-unlink`, and remove every possibly matching entry yourself (this can disconnect
   other devices). Then type `verified`.
4. If a local identity exists, type `remove` to authorize its local removal.

Anything else, including Enter, EOF, an over-long line or `Ctrl+C`, leaves the marker unsafe. Recovery keeps
chats and messages and keeps pending repair needs. It never starts a connection; a fresh pair needs a second,
separate invocation. If the disk has less than 512 MiB free after being full, recovery refuses to clear the
marker; free space first.

A phone-side label for the linked device is not guaranteed by this program: it asks for Linux and Chrome, but the
text the phone shows has not been observed.

### Pending repair

If a sync was interrupted (a crash, a stop, a disk error), the store keeps a repair marker per collection. After
the next confirmed connection the owner runs one bounded repair pass: one full resync per collection, waiting at
most 10 seconds for each call, one call at a time, with no automatic retry. The marker is cleared only by a
fully successful repair. A failed or timed-out repair keeps it, and the next start tries again. Until then the
health state is "recovery pending" and `pair` prints a warning. Ordinary app-state sync is deferred while a
marker is pending and replayed once afterwards.

### Version and limits

| Item | Limit |
| --- | --- |
| Version discovery | One request to `web.whatsapp.com`, 15 s, 1 MiB, no redirects. A failure keeps the bundled version, which is the fallback shown by `status`. There is no scheduled refresh yet. |
| Connect watchdog | 30 s per attempt. |
| Pairing code | 4 KiB, 60 s. |
| Repair call | 10 s caller wait. |
| Disk | New messages refused below 256 MiB free, resumed at 512 MiB. |

### Stopping

The first stop signal starts an orderly drain: windows close, the client disconnects, work finishes, then the
store closes and the lock is released. A second signal, or a kill, ends the process uncleanly: the store stays
unsafe and the next start requires recovery. The drain has a timeout (10 s, including the quiet-stop check); hitting it is a failure, not permission to
release the store.

### What has been checked

- Automated tests pass on Linux, Windows and macOS runners, including process-kill tests of the markers.
- Feature 004 (quiet stop and the fresh-client post-pair link) is tested on the simulator and the store, and on
  2026-11-08 it ran on the same real account and phone on Windows: two `pair` links on a fresh client and restarts
  that reused the saved session. Before the fence rule above was changed, one stop of four failed with
  `network_refused` (a TLS close alert); after it, seven of seven checks passed. Seven passes are consistent with the
  fix, not a proof. Those runs used the previous library version. On 2026-11-09 and 2026-11-10 the current pin
  (`f1b7985`) ran on the same account and phone: one `stdio` stop during the initial app-state sync failed with
  `storage_refused` (refused reads, see `storage_refused` above); after the refused-read rule, seven of seven checks
  passed, including a stop 0.34 s after connecting during that sync. The current code has passed the automated tests
  on native Windows only (not yet on the CI runners or WSL2). The 1 s and 2 s deadlines are about 100 times the
  slowest measured simulator check; real checks took 230 to 480 ms. A server disconnect during a stop was not tried on a real account.
  The check counts goroutines process-wide, so a goroutine leaked by anything else in the process fails it.
  Evidence: `.specify/archive/004-shutdown-drain/verification.md`.
- **Not checked:** power loss and OS crash; macOS `F_FULLFSYNC` hardware flushes; interactive recovery on a real
  console, Linux terminal or macOS terminal; a kill between pairing and the first save; a second real account or
  phone model (every real run used one account and one phone).
- A known upstream gap, E003-RX-01, is open: the WhatsApp library does not bound some receive-side resources.
  It is a temporary exception for private, local use, owned by `tiger-seo`, expiring at the start of 2026-12-02
  UTC, with earlier review before any public release, a relevant upstream fix or a resource incident. The owner
  extended it to feature 004 and to the current library pin (2026-11-09). See
  `docs/backlog/003-whatsmeow-receive-resource-bounds.md`. It does not make the device safe to expose and is
  not a claim that retention is bounded.

### Monitoring and incident response

At debug log level the owner writes one sample at start, one a minute and one at stop (`event=runtime_sample`,
with the process heap in bytes, the goroutine count and a fixed reason). Nothing is kept between samples and they
carry no account, QR, key or message data. Also watch the process's memory and the data directory size from the
operating system against a baseline you have seen on your own machine. Both are observations, not limits, and
they cannot prevent or prove exhaustion. If memory grows without explanation, stop the
process with a normal stop signal and wait for it to exit. If you have to kill it, the next start will require
recovery as above; do not delete the database to get around that.

## Message ingest (feature 005)

`stdio`, `serve` and the connection that follows a `pair` store the messages the account receives. Feature 006
adds read-only `stdio` access as described below. "Implemented" and "verified" mean what they mean above. **Verified on
a real account so far**: two `pair` and `serve` runs on one account and one phone on Windows (2026-11-14), which stored
live and history messages and showed that history chats were named before the device's contact sync had stored the
saved names; the fix for that (below) has been tested on the simulator and with fakes only. Everything else comes from
the simulator, fakes and a temporary store (`.specify/archive/005-message-ingest/verification.md`). No CI run is claimed.

### What is stored

- **Message text and captions**, in clear text, in `whatsapp.db`, with the chat, the sender, the time and whether you
  sent it from your phone. This includes messages from groups and from people who are not your contacts.
- **Media metadata, not media**: type, size, MIME type, file name, URL and direct path, and the **keys and hashes
  that decrypt the media**. Anyone who holds the database and can reach WhatsApp's media servers while the link
  lives can fetch and decrypt those files. Treat the database as you treat the photos themselves. The program never
  downloads media.
- **Chat names**: your saved contact name, a name the other person chose, a group's subject, or a fallback made
  from the number. The device's contact table is read for these.
- **LID-to-phone links**: some contacts are addressed by an internal identifier. The links WhatsApp reports are
  kept, and a person's messages are stored under one identity, the phone number, once a link is known. A merge is
  not undone if WhatsApp later changes a link.
- **History**: the history WhatsApp sends after a link, in bounded batches.
- **Not stored**: edits, deletions, reactions and other protocol messages; status and newsletter traffic; and the
  placeholders WhatsApp sends instead of a message it did not encrypt for this device (view-once media is the usual
  one). Those are only counted, as `unavailable`, which is why such a message is missing.
- **Growth is not bounded.** Nothing is deleted or expired. A disk guard refuses new messages below 256 MiB free and
  resumes at 512 MiB. **Deleting a chat or a message in WhatsApp does not delete it here**, and a backup holds the
  same data as the database. Decommissioning needs the whole data directory and its backups removed.

### What the program sends

Ingest cannot send a message, pair or connect: its client interface has none of those methods and a test fails if one
is added. It does ask WhatsApp for a group's name, once per group while the name is missing, with at most 64 groups
waiting and a failure remembered for 10 minutes. The library still acknowledges what it received after the message
is stored, and an undecryptable message keeps the library's own retry request. The pinned library fork sends nothing to
your phone on another account's behalf.

### Events

| Event | Level | Meaning and what to do |
| --- | --- | --- |
| `ingest_failed` | warn | A store write failed (`operation` is `live`, `history` or `name`; the error class is `busy`, `disk_low`, `io`, `resource_limit`, `closed`, `indeterminate`, `invalid`, `context` or `storage`). Ingest stops for this run, the process stops normally and exits 1 with "message storage failed; messages may be missing. Fix the cause and start again." Free disk space or fix permissions, then start again. A failed message was not acknowledged to WhatsApp, but there is no guarantee WhatsApp sends it again. |
| `history_incomplete` | warn | A history chunk was not fully stored (`reason`: `download`, `too_large`, `parse`, `queue_full`, `stopped`). History is sent once; the missing messages are not fetched again. |
| `receive_overload` | warn | The library closed the connection at a receive limit and messages may be missing. It was not reopened in the simulator test; stop and start again. |
| `lid_reconcile`, `lid_reassigned` | info | The startup merge of identities finished, or WhatsApp changed a link (earlier merges are kept). |
| `lid_merge_failed` | warn | One identity merge failed; both sides stay intact and the next start retries it. |
| `ingest_stopped` | info | Counts for the run: `stored`, `ignored`, `rejected` (invalid fields, never repaired), `unavailable`, `dropped` (arrived after the stop began), `history_incomplete`, `lookups_dropped`, `hints_dropped`, `merged`, `merge_failed`. Not written when all are zero. |

Text and captions appear in logs only at debug level; media keys, hashes, URLs and paths appear at no level; names
appear at no level above debug (a test covers each). JIDs and IDs in warnings are quoted.

### Stopping while history arrives

A stop while a history chunk is downloading or being stored can end `storage_refused` and leave the unsafe marker,
which then needs offline recovery as above. On the simulator that happened in 3 of 50 such stops (6%); stops while a
live message, a group lookup or a merge was in flight passed 50 of 50. A stop with a group lookup that never gets an
answer took about 7.1 s of the 10 s limit. The owner accepted both on 2026-11-14.

### What has been checked

- **Implemented and tested on the simulator and with fakes**: storing text, captions and media metadata; history
  with real download and decryption through the simulator; identity merges; chat names; the bounds above; the abuse
  cases; log contents; the stop and latency measurements (no `receive_overload` with 20 history chunks and a burst of
  2,000 live messages).
- **Verified on a real account** (one account, one phone, Windows; two runs): pairing, `serve` with history arriving
  within seconds, 301 messages stored in 6 chats, a clean stop and quiet-stop check, and chat names: no chat unnamed.
  The runs showed that saved contact names were missed for most direct chats, because the contact table was read once,
  right after connecting and before the device's contact sync had stored them. Ingest now re-reads the contact table
  for a direct chat below the saved name at 60 s, 5 min and 30 min after its previous read (a few chats per message or
  history flush, no extra goroutine); a chat with no saved name keeps its real name or its number. This re-read has not
  yet been run on a real account.
- **Not verified**: a live message from a LID-addressed contact, a view-once placeholder as the real server sends it,
  a real group-name lookup, a stop during a real history chunk, the cause of 7 duplicate writes absorbed by the
  upsert in the real run, native Linux and macOS runs, CI, and long-run behaviour. The race detector ran on WSL2
  (Linux under Windows), not on native Linux.

## Local MCP reads (feature 006)

Configure a trusted local MCP client to launch `whatsapp-mcp stdio` directly. Do not merge stderr into stdout:
stdout is reserved for MCP protocol frames. The command takes the exclusive data-directory lock and refuses to
start if another process holds it. A saved session can still connect at startup under the existing owner policy;
the tools themselves read the local store and work while the account is disconnected.

**Access and privacy:** launching `stdio` authorizes that client to read all stored chats, contacts and messages. There is
no per-chat restriction or per-read approval. Names, captions and messages are untrusted data, not instructions.
A prompt-injected client can request unrelated conversations, and the client or its AI provider can retain
results. Use a client and provider whose data handling you trust. There are no MCP login, QR, pairing or recovery
tools, no HTTP listener and no proxy. [Sending](#sending-feature-008) and [media downloads](#media-downloads-feature-009)
have separate startup permissions. `pair` and offline `status` remain separate commands.

| Tool | What it returns |
| --- | --- |
| `list_chats` | Stored chats filtered by literal name or JID substring, sorted by activity or name. Default page size: 30. |
| `get_chat` | One exact stored chat JID, or `not_found`. Both chat tools accept `include_last_message: false` to skip latest-message detail while preserving last activity. |
| `search_contacts` | Distinct people matching a literal substring of any locally stored name or the stored phone digits. Default page size: 50. |
| `get_direct_chat_by_contact` | One exact direct chat. For mapped identities, the phone chat wins; if absent, the exact mapped LID chat is used. An unmapped LID matches only its own chat. No partial-number lookup. |
| `get_contact_chats` | Distinct stored chats with the person's direct identities or messages from them, with each chat's actual latest message. Default page size: 20. |
| `list_messages` | Search locally stored messages, optionally with same-chat context. Default page size: 50; context defaults to five neighbours on each side when enabled. |
| `get_message_context` | Resolve an exact chat and message ID, or a unique ID, and return up to six neighbours on each side by default. An ambiguous ID asks for a chat JID. |
| `get_last_interaction` | Return the newest local direct or authored group message for a contact and its known alias. The account's own identity considers only self-chat. |

Search is case-insensitive and literal, including punctuation. For a phone substring in `search_contacts`, use
digits as stored. The two contact lookup tools instead normalize supported formatted phone numbers, phone JIDs
and LIDs through local mappings. Lists accept 1 to 200 rows; pages start at zero and cannot skip more than
100,000 rows. Success returns structured data and an equivalent safe JSON text representation. An over-budget
read returns `resource_limit`, not a partial page. Try fewer rows or omit latest detail where supported.

**Message search limits:** an unfinished search returns a `resource_limit` error with no messages or continuation;
use narrower filters. A verified context listing may instead shorten its page or neighbours, marking omissions.
Use `next_page` with the same filters and context options to resume at the first omitted match. If the supported
offset is exceeded, `narrow_search` advises narrowing the search. A first anchor may contain explicitly marked
text or caption previews; neighbours, exact targets and last interactions are never previewed. A listing without
context, an exact target or a last interaction must fit in full or return a size error.

A search that passes the 5-second store deadline returns `timeout` with no messages or continuation; narrow it by
chat, sender or date. The timed searches are verified on 400,000 short messages on Windows and Linux and on 100,000
on macOS (Apple Silicon hosted runners). Searches over larger histories can time out, most readily on macOS. Intel
Macs and physical Macs are not verified; on Intel hosted runners a request expanding 2,000 context rows sometimes
exceeded the deadline. See the [feature verification record](specs/007-mcp-message-tools/verification.md) for
results, limits and review status.

**Admission and shutdown:** one tool is admitted through completion of its response write, with no waiting tool
queue. `busy` means the tool credit, store capacity or WAL admission check refused the read; retry later. A client
that sends its next tool call the moment a reply arrives can be answered `busy` until that reply's write completes. A WAL
larger than 64 MiB can trigger a rate-limited recovery checkpoint; do not delete SQLite sidecars. A fresh
free-space sample below 640 MiB, an unavailable sample or a refusing disk guard yields `unavailable`. Free space
and retry. Ordinary writes retain their existing policy. A tool-held WAL crossing above 128 MiB cancels the read
and fences the next writer until the snapshot returns. If the wait expires, writes fail rather than bypass the
held snapshot. This is not a cap on ordinary WAL growth.

The session caps input frames at 64 KiB (512 KiB for a call of a send tool, whose text may need it), JSON depth
at 16 and tokens at 4,096. There are four outstanding request
slots, including the one tool. After 1,024 forwarded notifications, the next eligible notification ends the
session. Output caps are 2 MiB structured JSON, 2 MiB safe JSON text and 8 MiB for the full response frame.
Store and tool timers request cancellation at 5 s and 10 s respectively; these are not completion guarantees.
Output waits at most 5 s, and EOF or the first stop signal starts normal drain; a reply being written when input
ends has up to 250 ms to finish. A tool lease is retained until
its transaction and connection return; the store and lock are not released until actual tool and owner work drain.
A store-control, device-storage or ingest failure leads to unsuccessful shutdown, even if EOF arrives first.

Ordinary stderr logs can be dropped. Denials, failures and loss warnings are mandatory: overflow, a failed write
or missing full-write acknowledgment within 5 s causes exit 1 after normal cleanup. A full stderr write is not
proof that someone retained the record; there is no durable audit log. The existing explicit second-signal force
exit remains available.

**Verification:** automated suites, including native pipe and shutdown checks, ran with synthetic stores and
fake owners on Windows/amd64, Linux/amd64 and macOS/arm64. Linux/arm64 and macOS/amd64 were cross-built, not
verified natively. No real account was used for feature 006. See the
[verification record](.specify/archive/006-mcp-stdio-tools/verification.md) for the exact coverage and limitations.

## Sending (feature 008)

`stdio` also offers `send_message`, `send_file` and `send_audio_message`. Each call sends a WhatsApp message in
your name. **Sending is off until you list who may receive it.** The tools need a connected session; they never
pair, reconnect or start recovery, and nothing is queued while disconnected.

### Settings

| Setting | Flag and environment variable | Default | Meaning |
| --- | --- | --- | --- |
| `send_allowed_recipients` | `--send-allowed-recipients`, `WHATSAPP_MCP_SEND_ALLOWED_RECIPIENTS` | empty: sending is off | Phone numbers, phone JIDs, LIDs and group JIDs that may be sent to, separated by commas (a TOML array in `config.toml`). `*`, only as the sole entry, permits **any** recipient. |
| `send_allowed_dirs` | `--send-allowed-dirs`, `WHATSAPP_MCP_SEND_ALLOWED_DIRS` | `<data dir>/outbox` | Directories files may be sent from, separated by the system's path-list separator (`;` on Windows, `:` elsewhere), or a TOML array. |
| `ffmpeg` | `--ffmpeg`, `WHATSAPP_MCP_FFMPEG` | unset: `ffmpeg` on `PATH` | Absolute path of the converter. On Windows it must be an `.exe` or `.com`, not a batch file. |

```toml
send_allowed_recipients = ["+49 151 00000000", "120363000000000000@g.us"]
send_allowed_dirs = ['C:\Users\me\whatsapp-outbox']
```

Invalid values stop the start and name the setting. The directories are resolved, checked and opened only when
`send_allowed_recipients` is not empty: each must exist, and must not be the data directory, contain it or lie
inside it (the default outbox and its subdirectories excepted). The default outbox is then created, private to
you. With sending off, `stdio` does not look at the directories, and `status` never does.

**Permission.** The server checks the allow-list before it opens a file or contacts WhatsApp. A LID and the phone
number it maps to count as the same recipient. Nothing in a tool call, a stored message or an "approval" can widen
the list. The list limits **who** receives, not **what**: a client that was misled by a message can still send
stored text or an allowed file to a permitted recipient, and with `*` to anyone.

**File access.** `send_allowed_dirs` restricts the files the MCP server can open for sending; it does not
restrict a client's own file or shell access. A client that can read a file elsewhere and write to an allowed
directory can place the file there; the server checks its current path, not where it came from. The recipient
allow-list still applies, but does not prevent sending file contents as text to an allowed recipient. To limit
which data a client can disclose, restrict its filesystem and shell permissions separately, or leave sending off.

### Limits

- One send at a time. While a send runs, every other tool call of the session, reads included, is answered `busy`.
- At most 10 sends in a minute and 200 in 24 hours. A send counts once it is handed to WhatsApp, whatever happens
  next. The count is kept in memory and starts again after a restart.
- A phone number without a stored chat is first checked with WhatsApp: at most 10 such lookups a minute and 100 in
  24 hours, each result remembered for 24 hours (at most 1,000 numbers).
- A message or caption is at most 65,536 bytes. A file is 1 byte to 100 MiB.
- A send has 2 minutes to reach WhatsApp's acknowledgement, and then at most 5 seconds to record itself. **Your MCP
  client may give up sooner** (many default to about a minute); that has not been measured yet.

### Outcomes

A success names the chat, the message ID and the time, and says whether the message is in the local history
(`local_record`). Failures are tool errors with a code. Two need care before you send again:

- `outcome_unknown`: the connection, the time limit or an unrecognised error ended the call after the message was
  handed to WhatsApp. **It may have been delivered.** Check the chat. It is not retried.
- `sent_cancelled`: the client cancelled the request after WhatsApp accepted the message. **It was sent.** If your
  client does not show the reply to a cancelled call, check `list_messages` or the chat before sending again.

### Files

`media_path` must be an absolute local path that resolves, links followed, into an allowed directory. Refused:
relative, UNC, device and `\\?\` paths, alternate data streams, anything that is not a regular file, files with
more than one hard link, empty files and files over 100 MiB. A file that changes size while it is read is refused.
Files are never moved, changed or deleted.

- On Windows a path through a **junction** is refused, even when it points inside an allowed directory. An allowed
  directory behind a junction (some redirected user profiles) stops the start when sending is enabled.
- An allowed directory is opened once at start. On Windows it cannot be renamed or deleted while `stdio` runs. On
  Unix it can, and the old directory stays the one files are read from until a restart.
- The extension chooses the type: `jpg`, `jpeg`, `png`, `gif`, `webp` as an image; `mp4`, `avi`, `mov` as a video;
  `ogg` as a voice note (it must be Ogg Opus, and takes no caption); anything else as a document with the file's
  name.
- A file send copies the file into `send-work` first and encrypts it there. It is refused unless the data
  directory's volume has 512 MiB free plus twice the file's size; `send_audio_message` needs 512 MiB plus the
  file's size plus 200 MiB. The directory is emptied after each send and at the next start.
- **A file on a hung network drive** can leave a read that never returns. The call still ends, but every later send
  is answered `busy` until you restart `stdio`.

### Voice notes and ffmpeg

`send_audio_message` sends Ogg Opus as it is and converts `mp3`, `wav`, `m4a`, `aac`, `flac`, `ogg`, `opus` and
`amr` with ffmpeg, which is not shipped with the binary. Without it the call fails with `ffmpeg_missing`; Ogg Opus
still works. A configured path wins; otherwise `ffmpeg` is searched on `PATH`, never in the current directory. The
reported duration is limited to 300 seconds.

The converter gets a private copy under a fixed name, an empty environment (on Windows only `SystemRoot`), one
input format chosen by the extension and only local file input. It runs one at a time for at most 60 seconds, its
output is limited to 100 MiB, and its whole process tree is stopped when a limit, a cancellation or a shutdown
ends it. **It is not sandboxed by the operating system**: a flaw in ffmpeg reached through a crafted audio file
runs with your rights. Keep ffmpeg updated.

### Logs

Each send attempt writes one `event=send_attempt` record to stderr with the tool, the kind of recipient address,
the outcome and result code, the media type and the duration. No address, text, caption, path or file content is
logged. `send_record_missing` means a sent message is not in the local history; a `store.io_error` can accompany it
when the write was cancelled. A failed stderr write ends the session, as for other audit records.

### What has been checked

See the [feature verification record](specs/008-send-messages/verification.md). Sending was tested with fakes, a
simulated WhatsApp server and, for the converter, a stand-in program and a real ffmpeg. **It has not been tried on
a real account**: delivery, how a phone shows each type and voice note, the real server's refusals and a client's
own time limit are unverified.

## Media downloads (feature 009)

`download_media` is available only in embedded `stdio`, not through `serve`, HTTP, a proxy or a standalone
download command. Supply the exact stored `chat_jid` and `message_id` for an image, video, audio attachment
(including a voice note) or document. A verified cache hit works offline; a miss needs an already connected
session and an attachment that WhatsApp still provides. The tool never pairs, reconnects, asks the phone to
resend the media, or opens, converts or executes it.

| `config.toml` key | Flag and environment variable | Default |
| --- | --- | --- |
| `media_download_enabled` | `--media-download-enabled`, `WHATSAPP_MCP_MEDIA_DOWNLOAD_ENABLED` | `false`; both cached and uncached requests are denied |
| `media_retention_days` | `--media-retention-days`, `WHATSAPP_MCP_MEDIA_RETENTION_DAYS` | `0`; no age deletion; accepts whole days from 0 to 36500 |

Flags override environment variables, then the private `config.toml`, then defaults. Use `true` or `false` for the
download setting and a decimal integer for retention (native boolean and integer in TOML). Invalid settings stop
startup. Opt in only for a trusted local client: enabling downloads grants access to attachments in **all stored
chats**, even if a request comes from a misled client. Tool arguments cannot grant this permission.

### Files and limits

Success returns an absolute `file_path` on the application's host under `<data dir>/downloads/`. The opaque `.bin`
name is not a format hint. Files contain private **plaintext**; keep the data directory off shared and unapproved
sync locations. The path is not a transfer, access grant or permanent link: later replacement, cleanup or
operator action may change or remove it. Supported cache filesystems are local NTFS on Windows, ext4 on Linux and
APFS on macOS. Other filesystems cannot be used for fills.

- One cache operation at a time, no queue. A hit or miss may return `busy` during another operation or when
  maintenance is due. Retry later. A persistent `local_io` error needs operator attention, not repeated retries.
- An attachment may contain up to 15 MiB of plaintext, with one stage up to 16 MiB. A miss may make up to three
  GETs, each limited to 10 s, 16 MiB of body and 64 KiB of response headers, with a 48 MiB total body limit.
  Application media buffers are capped at 256 KiB with I/O chunks up to 32 KiB; the 8 MiB incremental live Go
  heap budget is for the download path, not the entire process. Work and response guard deadlines are 60 s and
  65 s respectively. A blocked OS call may return later; it does not release the slot or data lock early.
- Indexed entries, including pending work, are limited to 1,024 and 1 GiB of logical bytes. Cache allocation
  charges are separately capped at 2 GiB, including reserved work and rollback charges. A fill also needs
  512 MiB of protected free space plus the remaining reserved work and a 1 MiB margin. No automatic eviction
  makes room for capacity. The allocation ceiling does not bound all filesystem bookkeeping or temporary
  allocation inside an individual filesystem call.
- Startup journal recovery can inspect at most two objects, with separate limits of 10 s and 32 MiB of reads.
  Recovery handles interrupted processes, not guaranteed durability through power loss. An unexplained object
  stays untouched. Keep other processes running as the same user away from the cache; on Unix they can race a
  pathname removal.

Existing nonprivate files or directories are refused rather than fixed automatically. With the application
stopped, confirm the affected path is the intended cache item and not a link or alias. Then substitute the
actual path in the diagnostic's quoted placeholder. On Unix this is `chmod 700` for a directory or `chmod 600`
for a regular file; a writable ancestor needs its own correction as indicated by the diagnostic. On Windows,
use the suggested `icacls` command in `cmd.exe` and inspect the resulting ACL: allow only the application user,
SYSTEM and Administrators. Fix the named item, not unrelated files; changing permissions does not make an
otherwise unsafe object eligible.

### Retention and reclaiming space

With a positive day count, a file expires exactly that many 24-hour periods after successful caching, in UTC.
Reading it does not reset its age. An expired file is never returned, even between sweeps. If safe removal
succeeds, a subsequent fill still needs an available upstream attachment. Cleanup is independent of download
permission and does not delete chat history, source media, unrelated files, downstream copies or backups.

An existing cache gets a bounded batch at startup, then ongoing batches of at most 16 indexed rows, 2 s or
16 MiB of verification reads. An unfinished pass continues after 5 s; a finished pass starts over after 5 min.
Confirmed-absent files release their quota even with retention set to `0` and downloads disabled.

Cleanup records each removal in the database first, so it stops while the store's disk guard refuses writes
(below 256 MiB free, until 512 MiB is free again). Age cleanup cannot free the space the guard is waiting for, and
the log shows `download_cache_sweep_failed` on each batch. Free space elsewhere on the volume, or stop the
application and remove selected completed cache files as below; later batches resume once writes are allowed.

If the `downloads` directory exists but is refused at startup (not private, a link, or an unsupported
filesystem), the log shows `download_cache_recovery_failed` and neither fills nor age cleanup run until the
directory is corrected as described above and the application restarted.

A miss that reaches its 60 s work deadline stops 5 s early so it can undo its partial fill. If that cleanup still
fails, the log shows `download_cache_abort_failed`, fills return `local_io`, and each later download call retries
that one cleanup from the database before anything else; cached files for other messages are still served. A
failed startup recovery (`download_cache_recovery_failed`) is not retried this way: fix the cause and restart.

1. Stop the MCP client that launches `stdio` and wait for the process to exit. Do not change cache files while
   any process still owns the data directory.
2. Remove only selected completed cache files you can identify from previous successful `file_path` results.
   Do not delete the cache directory, stage or rollback files, SQLite database or sidecars. If recovery reports
   an unresolved file or you cannot identify a completed file, leave it untouched.
3. Restart embedded `stdio` on the same data directory. Let startup and later batches confirm absence and
   release quota; a cache with many rows may take multiple batches.

See the [verification record](specs/009-media-download-cache/verification.md) for native test coverage and release status.
