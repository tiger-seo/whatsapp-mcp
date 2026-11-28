# `send_allowed_dirs` does not bind an agent that can reach the file system

**Created**: 2026-11-28

**Status**: Owner decision recorded on 2026-11-28. Keep the setting and document its limits; no runtime change.

## Problem

`send_allowed_dirs` limits which files `send_file` and `send_audio_message` may read: only files inside an allowed
directory (by default `<data dir>/outbox`) are sent. The check guards the MCP server, not the assistant. An
assistant with independent read access to a file and write access to the outbox can place that file there. The
server checks where it opens the file, not where the file came from.

Observed on 2026-11-28 while sending from the owner's account: a video in `Downloads` was refused with
`file_refused`; the assistant then moved it into `outbox` and sent it. The copy of an MP3 from a Dropbox folder was
made the same way.

The recipient allow-list (`send_allowed_recipients`) is the control that decides who receives a message, and it is
not affected by this. The `send_allowed_dirs` check still stops a client that has only the MCP tools.

## Options

| Option | Cost |
| --- | --- |
| Keep the setting and document that it does not sandbox the client (chosen) | Keeps the server-side restriction and configurable directories without adding prompts. |
| Remove the setting and always send from the outbox | Simpler configuration; the outbox is still the only allowed directory, so a client that can write there poses the same risk. |
| Require owner approval of the exact attachment and recipient through a trusted interface separate from the agent | Adds a confirmation for every attachment, including files already in the outbox. Does not prevent disclosure through text sends. |

The limitation is documented in the [README](../../README.md) and [operator guide](../../OPERATIONS.md#sending-feature-008).

## Review trigger

Before the first release that offers sending, verify that the public documentation still states this limitation.
