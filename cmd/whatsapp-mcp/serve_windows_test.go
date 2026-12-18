package main

import "testing"

// A real process receives Ctrl+Break. A test cannot send Ctrl+C to one child only: a new process group ignores
// it. Go reports both as os.Interrupt, which the in-process stop test sends.
func TestServeProcessStopsOnCtrlBreak(t *testing.T) {
	testServeProcessStop(t, "interrupt")
}
