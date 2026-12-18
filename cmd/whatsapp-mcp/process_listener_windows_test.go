package main

import (
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Only serve listens, and only on the address it was given.
func TestProcessUnpairedShellsOpenOnlyTheAskedListener(t *testing.T) {
	for _, kind := range []string{"stdio", "serve"} {
		t.Run(kind, func(t *testing.T) {
			args := withListen(t, kind, kind, "--data-dir", privateDir(t))
			var want []string
			if kind == "serve" {
				want = []string{args[len(args)-1]}
			}
			p := start(t, true, childEnv(), args...)
			p.waitOwner(t)
			out, err := exec.Command("netstat", "-ano", "-p", "tcp").Output()
			if err != nil {
				t.Fatalf("inspect TCP listeners: %v", err)
			}
			pid := strconv.Itoa(p.cmd.Process.Pid)
			var listening []string
			for _, line := range strings.Split(string(out), "\n") {
				fields := strings.Fields(line)
				if len(fields) >= 5 && fields[len(fields)-1] == pid && strings.EqualFold(fields[len(fields)-2], "LISTENING") {
					listening = append(listening, fields[1])
				}
			}
			if !slices.Equal(listening, want) {
				t.Errorf("%s listens on %v, want %v", kind, listening, want)
			}
		})
	}
}
