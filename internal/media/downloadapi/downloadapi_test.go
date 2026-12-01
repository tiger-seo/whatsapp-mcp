package downloadapi_test

import (
	"github.com/tiger-seo/whatsapp-mcp/internal/media/downloadapi"
	"go.mau.fi/whatsmeow"
)

// Keep the production port independent of Whatsmeow while checking its file contract against the pin.
var _ whatsmeow.File = (downloadapi.Stage)(nil)
