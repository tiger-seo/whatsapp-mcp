package media

import (
	"errors"
	"testing"

	"github.com/tiger-seo/whatsapp-mcp/internal/media/downloadapi"
	"github.com/tiger-seo/whatsapp-mcp/internal/store"
)

func TestDownloadCacheKeyAndSource(t *testing.T) {
	key := store.MediaCacheKey{ChatJID: "100@lid", MessageID: "same", MediaType: "image"}
	for _, other := range []store.MediaCacheKey{
		{ChatJID: "101@lid", MessageID: "same", MediaType: "image"},
		{ChatJID: "100@lid", MessageID: "other", MediaType: "image"},
		{ChatJID: "100@lid", MessageID: "same", MediaType: "video"},
	} {
		if cacheKeyDigest(key) == cacheKeyDigest(other) {
			t.Fatalf("key digest did not include all fields")
		}
	}
	n := int64(100)
	meta := store.MediaMeta{DirectPath: "/attachment?token=fixture", URL: "https://ignored.invalid", FileName: "../ignored", FileLength: &n,
		FileSHA256: make([]byte, 32), FileEncSHA256: make([]byte, 32), MediaKey: make([]byte, 32)}
	if src, err := downloadSource("image", meta); err != nil || src.PlaintextBytes != n || src.DirectPath != meta.DirectPath {
		t.Fatalf("valid metadata: %v", err)
	}
	for _, path := range []string{"", "//authority.invalid/a", "/a/../b", "/a/%2e/b", "/a%2fb", "/a%5cb", "/a#f", "/a?x=%", "/a?%68ash=x", "/a?mms-type=x", "/a?__wa-mms=x", "/a?x=%0a"} {
		meta.DirectPath = path
		if _, err := downloadSource("image", meta); !errors.Is(err, downloadapi.InvalidMediaInfo) {
			t.Errorf("unsafe path %q: %v", path, err)
		}
	}
}
