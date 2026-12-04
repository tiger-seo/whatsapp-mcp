package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tiger-seo/whatsapp-mcp/internal/media/downloadapi"
	"github.com/tiger-seo/whatsapp-mcp/internal/private"
)

var downloadMessages = map[downloadapi.Code]string{
	downloadapi.InvalidInput:          "Supply a valid chat_jid and message_id and no extra fields (at most 256 UTF-8 bytes per identifier).",
	downloadapi.DownloadDisabled:      "The owner must enable media_download_enabled at startup. No lookup took place.",
	downloadapi.MessageNotFound:       "The exact stored message does not exist.",
	downloadapi.NotMedia:              "The stored message has no supported attachment.",
	downloadapi.InvalidMediaInfo:      "The stored attachment metadata is incomplete or unsafe.",
	downloadapi.MediaChanged:          "The stored attachment changed. Retry against the current message.",
	downloadapi.ConnectionUnavailable: "The existing authorized session is unavailable. This tool does not start or recover it.",
	downloadapi.AttachmentUnavailable: "The service did not provide the attachment. No phone re-request was made.",
	downloadapi.VerificationFailed:    "The attachment could not be verified.",
	downloadapi.CapacityExceeded:      "A transfer, disk or cache budget was exceeded. For a full cache, stop the app and remove selected complete cache files, not SQLite or journal files. Reconciliation releases the charges for confirmed-absent files.",
	downloadapi.LocalIO:               "Resolve the local cache or storage problem before retrying.",
	downloadapi.Busy:                  "Download cache is busy; retry later.",
	downloadapi.Cancelled:             "The download was cancelled.",
	downloadapi.DeadlineExceeded:      "The download exceeded its work deadline.",
}

func downloadResult(path string, err error) (*sdk.CallToolResult, downloadapi.Code) {
	var body any
	var code downloadapi.Code
	if err == nil && filepath.IsAbs(path) {
		body = map[string]string{"file_path": path}
	} else {
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			code = downloadapi.DeadlineExceeded
		case errors.Is(err, context.Canceled):
			code = downloadapi.Cancelled
		default:
			if !errors.As(err, &code) || downloadMessages[code] == "" {
				code = downloadapi.LocalIO
			}
		}
		message := downloadMessages[code]
		if code == downloadapi.LocalIO {
			if remedy := private.RemedyTemplate(err); remedy != "" {
				message += " Replace the quoted path placeholder with the affected local path, then " + remedy + "."
			}
		}
		body = map[string]any{"error": map[string]string{"code": string(code), "message": message}}
	}
	text, _ := json.Marshal(body)
	return &sdk.CallToolResult{IsError: code != "", StructuredContent: body, Content: []sdk.Content{&sdk.TextContent{Text: string(text)}}}, code
}

func downloadOutputSchema() map[string]any {
	str := map[string]string{"type": "string"}
	return map[string]any{"type": "object", "additionalProperties": false,
		"oneOf": []any{map[string]any{"required": []string{"file_path"}}, map[string]any{"required": []string{"error"}}},
		"properties": map[string]any{"file_path": str, "error": map[string]any{"type": "object", "additionalProperties": false,
			"required": []string{"code", "message"}, "properties": map[string]any{"code": str, "message": str}}}}
}
