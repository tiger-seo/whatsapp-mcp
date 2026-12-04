CREATE TABLE media_cache (
    chat_jid TEXT NOT NULL CHECK (length(CAST(chat_jid AS BLOB)) BETWEEN 1 AND 256),
    message_id TEXT NOT NULL CHECK (length(CAST(message_id AS BLOB)) BETWEEN 1 AND 256),
    media_type TEXT NOT NULL CHECK (media_type IN ('image', 'video', 'audio', 'document')),
    digest BLOB NOT NULL UNIQUE CHECK (length(digest) = 32),
    state TEXT NOT NULL CHECK (state IN ('reserved', 'staged', 'verified', 'ready', 'removing')),
    bytes INTEGER NOT NULL CHECK (bytes BETWEEN 1 AND 15728640),
    allocation INTEGER NOT NULL CHECK (allocation BETWEEN bytes AND 2147483648),
    hash BLOB NOT NULL CHECK (length(hash) = 32),
    evidence BLOB NOT NULL CHECK (length(evidence) = 80),
    cached_at INTEGER NOT NULL CHECK ((state = 'ready') = (cached_at > 0)),
    old_bytes INTEGER NOT NULL CHECK (old_bytes BETWEEN 0 AND 15728640),
    old_allocation INTEGER NOT NULL CHECK (old_allocation BETWEEN old_bytes AND 2147483648),
    old_hash BLOB NOT NULL CHECK (length(old_hash) = 32),
    old_evidence BLOB NOT NULL CHECK (length(old_evidence) = 80),
    old_cached_at INTEGER NOT NULL CHECK ((old_bytes > 0) = (old_cached_at > 0)),
    PRIMARY KEY (chat_jid, message_id, media_type)
) STRICT, WITHOUT ROWID;

CREATE UNIQUE INDEX media_cache_pending ON media_cache ((1))
WHERE state IN ('reserved', 'staged', 'verified') OR old_bytes > 0;
