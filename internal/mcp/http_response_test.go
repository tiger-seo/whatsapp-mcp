package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// recordingConnection is the transport under the reply bound.
type recordingConnection struct {
	sdk.Connection
	writes int
	err    error
}

func (c *recordingConnection) Write(context.Context, jsonrpc.Message) error {
	c.writes++
	return c.err
}

// replyOfSize is a response whose encoding holds exactly size bytes.
func replyOfSize(t *testing.T, size int) *jsonrpc.Response {
	t.Helper()
	id, err := jsonrpc.MakeID("a")
	if err != nil {
		t.Fatal(err)
	}
	build := func(n int) *jsonrpc.Response {
		return &jsonrpc.Response{ID: id, Result: json.RawMessage(`"` + strings.Repeat("a", n) + `"`)}
	}
	empty, err := jsonrpc.EncodeMessage(build(0))
	if err != nil {
		t.Fatal(err)
	}
	return build(size - len(empty))
}

func TestHTTPReplyBound(t *testing.T) {
	// The preflight reserves room for the envelope, so it is the lower of the two bounds.
	largest := maxOutputFrame - 1024
	for preflightFrame(replyOfSize(t, largest)) {
		largest++
	}
	for !preflightFrame(replyOfSize(t, largest)) {
		largest--
	}
	for name, test := range map[string]struct {
		size    int
		failure error
		writes  int
		refused bool
	}{
		"at the bound":             {size: largest, writes: 1},
		"over the bound":           {size: largest + 1, refused: true},
		"far over it":              {size: 2 * maxOutputFrame, refused: true},
		"the client has gone away": {size: 100, failure: errors.New("stream not connected"), writes: 1},
	} {
		inner := &recordingConnection{err: test.failure}
		err := replyConnection{inner}.Write(t.Context(), replyOfSize(t, test.size))
		if (err != nil) != test.refused || inner.writes != test.writes {
			t.Errorf("%s: %v, %d writes", name, err, inner.writes)
		}
	}
}
