# A download does not tell the client what kind of file it is

**Created**: 2026-12-04

**Status**: Open; proposed after the owner's own use on a real account. No code changed.

## Evidence

On 2026-12-04 an agent downloaded a video with `download_media`. The published file has the opaque `.bin` name, so
the agent read its header to learn that it was an MP4, and then, asked by the owner, renamed it to `.mp4` inside the
download cache. It could not say whether the message carried a MIME type: the tools' answers do not include one.

The same day, after downloading an image, the owner said that a file ending in `.bin` is inconvenient.

The application does keep it. Ingest stores the sender's value in `messages.mime_type`, bounded by the store's
validation.

Renaming a published file takes it out of the cache's hands, as read from the code: the next request finds the file
missing and fetches it again, which fails if the service no longer has it, and the renamed plaintext file is an
unrelated file that retention never removes and the cache limits do not count.

## Proposal

- Return the stored MIME type with a successful `download_media` result, described as supplied by the sender and
  untrusted. Omit it when the message has none.
- Say in the tool description that the returned file must not be renamed, moved or changed, and that a client that
  wants a usable name should copy it elsewhere. Say the same in `OPERATIONS.md`, "Media downloads".

The cache file name stays opaque: no extension or name taken from the sender decides a path. A suggested extension,
if wanted, would come from a fixed table of known types and needs its own decision, as does returning the sender's
file name for documents.

## Tests

Through the in-memory transport: a result with a stored type, one without, and a hostile value (control characters,
path separators, very long text) that changes neither the returned path nor the protocol framing.

## Review trigger

A change to the `download_media` result or description, another report of a client changing a cached file, or before
the first release.
