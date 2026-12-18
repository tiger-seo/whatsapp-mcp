package mcp

import (
	"log/slog"
	"strconv"
	"time"
)

// The records of the HTTP service are ordinary ones: a client can cause any number of them, so they must be
// droppable. They hold fixed texts, counts and the service's own address, never anything a client sent.

func (d *Diagnostics) httpRecord(level slog.Level, message, fields string) {
	if level < d.level.Level() {
		return
	}
	d.queueOrdinary([]byte("time=" + time.Now().UTC().Format(time.RFC3339Nano) + " level=" + level.String() +
		" msg=" + strconv.Quote(message) + fields + "\n"))
}

func (d *Diagnostics) reportHTTPListening(address string) {
	d.httpRecord(slog.LevelInfo, "http listening", " address="+address)
}

func (d *Diagnostics) reportHTTPSession(opened bool) {
	message := "http session closed"
	if opened {
		message = "http session opened"
	}
	d.httpRecord(slog.LevelInfo, message, "")
}

// A refusal can be an attempt to get in, so it is a warning.
func (d *Diagnostics) reportHTTPRefused(reason refusalReason, count uint64) {
	d.httpRecord(slog.LevelWarn, "http requests refused", " reason="+reason.String()+" count="+strconv.FormatUint(count, 10))
}

func (d *Diagnostics) reportHTTPError() {
	d.httpRecord(slog.LevelWarn, "http server error", "")
}
