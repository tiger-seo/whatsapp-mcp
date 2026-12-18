package mcp

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// replyBound sits between a session's guard and its HTTP transport. It applies the output bound of stdio, and
// keeps a reply that cannot be delivered from ending the session.
type replyBound struct{ inner sdk.Transport }

func (t replyBound) Connect(ctx context.Context) (sdk.Connection, error) {
	c, err := t.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return replyConnection{c}, nil
}

type replyConnection struct{ sdk.Connection }

// Write fails for a message over the output bound, so that the guard closes the session. An error of the HTTP
// transport is not one: each reply belongs to its own request, which the client may have cancelled or dropped. The
// reply is discarded and is not delivered again.
func (c replyConnection) Write(ctx context.Context, msg jsonrpc.Message) error {
	if !preflightFrame(msg) {
		return errOutputFrame
	}
	b, err := jsonrpc.EncodeMessage(msg)
	if err != nil || !fitsOutputFrame(len(b)) {
		return errOutputFrame
	}
	_ = c.Connection.Write(ctx, msg)
	return nil
}
