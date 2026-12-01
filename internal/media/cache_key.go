package media

import (
	"crypto/sha256"
	"encoding/binary"

	"github.com/tiger-seo/whatsapp-mcp/internal/media/downloadapi"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
)

func cacheKeyDigest(key store.MediaCacheKey) [32]byte {
	data := []byte("whatsapp-mcp:cache:v1\x00")
	for _, field := range []string{key.ChatJID, key.MessageID, key.MediaType} {
		data = binary.BigEndian.AppendUint32(data, uint32(len(field)))
		data = append(data, field...)
	}
	return sha256.Sum256(data)
}

func downloadSource(kind string, meta store.MediaMeta) (downloadapi.Source, error) {
	switch kind {
	case "image", "video", "audio", "document":
	default:
		return downloadapi.Source{}, downloadapi.NotMedia
	}
	if meta.FileLength == nil || *meta.FileLength <= 0 || len(meta.FileSHA256) != 32 || len(meta.FileEncSHA256) != 32 || len(meta.MediaKey) != 32 {
		return downloadapi.Source{}, downloadapi.InvalidMediaInfo
	}
	if *meta.FileLength > store.MaxCachePlaintext {
		return downloadapi.Source{}, downloadapi.CapacityExceeded
	}
	if _, err := downloadapi.DirectPath(meta.DirectPath); err != nil {
		return downloadapi.Source{}, err
	}
	return downloadapi.Source{MediaType: kind, DirectPath: meta.DirectPath, PlaintextBytes: *meta.FileLength,
		PlaintextSHA256: [32]byte(meta.FileSHA256), EncryptedSHA256: [32]byte(meta.FileEncSHA256), MediaKey: [32]byte(meta.MediaKey)}, nil
}
