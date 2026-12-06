# whatsapp-mcp

A WhatsApp MCP server in a single Go binary. It connects to WhatsApp through
[whatsmeow](https://github.com/tulir/whatsmeow) and exposes it to LLM clients over MCP. It needs no Docker, no
PostgreSQL and no C compiler.

**Status:** in development. `whatsapp-mcp pair` links the binary to your WhatsApp account by QR code and
`whatsapp-mcp status` reports the local state offline. `whatsapp-mcp stdio` serves MCP tools: reading stored
chats, contacts and messages, and, once you enable them, sending and downloading attachments. Use `list_messages` to
search, `get_message_context` to read around a message, and
`get_last_interaction` to find the latest stored exchange with a contact. A verified context listing can include a
continuation when it exceeds the reply budget; an unfinished search, including one that runs out of time, never
returns partial results. See the
[verification record](specs/007-mcp-message-tools/verification.md) for completed checks and pending review.
`serve` does not expose MCP yet.

`stdio` can also send: `send_message` (text), `send_file` (an image, video or document from an allowed directory) and
`send_audio_message` (a voice note; formats other than Ogg Opus need ffmpeg). **Sending is off until you list the
recipients** in `config.toml` in the data directory:

```toml
send_allowed_recipients = ["+49 151 00000000"]
# send_allowed_dirs = ['C:\Users\me\whatsapp-outbox']   # default: the outbox directory in the data directory
# ffmpeg = 'C:\tools\ffmpeg\bin\ffmpeg.exe'              # default: ffmpeg on PATH
```

Sending has been tested offline only, not yet on a real account.

`download_media` saves the image, video, audio (including a voice note) or document of a stored message and
returns the file's path. **Downloading is off until you enable it**, in `config.toml` in the data directory:

```toml
media_download_enabled = true
# media_retention_days = 30   # default 0: downloads are never deleted for their age
```

or with `stdio --media-download-enabled=true`. Enabling it opens the attachments of **all** stored chats to the
client. Files are private plaintext under `<data dir>/downloads/`, with opaque `.bin` names. To open one, copy it
elsewhere and give the copy an extension; do not rename or move the file inside `downloads`. An attachment that
WhatsApp no longer provides cannot be fetched. See [Media downloads](OPERATIONS.md#media-downloads-feature-009)
for limits and cleanup, and the [verification record](specs/009-media-download-cache/verification.md) for what has
and has not been checked.

Launch `stdio` only from a trusted local client. It can read all stored chats, contacts and messages without per-read
confirmation, and the client or its AI provider may retain results. It can send, without asking you, to every listed
recipient. The tools cannot pair or recover.

`send_allowed_dirs` limits which files the MCP server can open for sending (by default, only in `<data dir>/outbox`).
It does not sandbox Claude Code or another client with its own file or shell access. Such a client can place
files in the outbox if it has write access there. See [Sending](OPERATIONS.md#sending-feature-008).

## Connect to Claude Code

Use a local `whatsapp-mcp` executable. If you are building from source, run `go build ./cmd/whatsapp-mcp`
from the repository root with `CGO_ENABLED=0`.

Replace the example path with the absolute path to your executable. Both commands use the default data directory.
If it does not already have a linked session, run `pair` and scan the QR code from WhatsApp's **Linked devices**
screen. Run `claude mcp add` from the project directory where you use Claude Code.

**Windows (PowerShell)**

```powershell
C:\tools\whatsapp-mcp.exe pair
claude mcp add --transport stdio --scope local whatsapp -- C:\tools\whatsapp-mcp.exe stdio
```

The example uses a path without spaces. In `cmd.exe`, do not wrap the path in single quotes: they become part of the executable name.

**macOS and Linux**

```sh
"$HOME/bin/whatsapp-mcp" pair
claude mcp add --transport stdio --scope local whatsapp -- "$HOME/bin/whatsapp-mcp" stdio
```

Start Claude Code in that project and run `/mcp` to check that `whatsapp` is connected. To verify that the tools
work, ask Claude to call `list_chats` with a small limit. `--scope local` registers the server only for you in
the current project. Claude Code starts `stdio` itself, so do not run it separately or reuse the same data
directory from another running client: only one process can hold its lock. This includes a second Claude Code
session in the same project. After changing the server's arguments, end the session and start a new one.

Running it, including where it keeps your data and how to back it up: [OPERATIONS.md](OPERATIONS.md).
