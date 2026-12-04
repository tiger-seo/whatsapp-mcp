package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tiger-seo/whatsapp-mcp/internal/wa"
	"go.mau.fi/whatsmeow/types"
)

// sendChildEvents names the directory of a send child process: the test process, started again, runs the command
// with a synthetic sending owner and reports what happened in files there.
const sendChildEvents = "WA_TEST_SEND_CHILD_EVENTS"

const sendChildPhone = "491511000001"

// sendingOwner is a synthetic owner with the fake send port.
type sendingOwner struct {
	*scriptedOwner
	*wa.FakeSendPort
	note func(string)
}

func (o *sendingOwner) BeginStop() {
	o.note("owner_stop")
	o.scriptedOwner.BeginStop()
}

// runSendChild runs the command in a process of its own, on the real standard streams. A send of the text
// "hold" waits for the file "release"; an upload of a file whose content starts with "hold" waits to be cancelled.
func runSendChild(events string, args []string) int {
	var steps []string
	note := func(step string) {
		steps = append(steps, step)
		_ = os.WriteFile(filepath.Join(events, "steps"), []byte(strings.Join(steps, "\n")), 0o600)
		_ = os.WriteFile(filepath.Join(events, step), nil, 0o600)
	}
	owner := &sendingOwner{scriptedOwner: newScriptedOwner(), note: note,
		FakeSendPort: wa.NewFakeSendPort(wa.SendIdentity{Phone: types.NewJID("490000000001", types.DefaultUserServer)})}
	owner.SetRegistration(sendChildPhone, wa.Registration{Registered: true})
	delivering := func(ctx context.Context) error {
		sent := owner.Calls().Deliveries
		if sent[len(sent)-1].Message.GetConversation() != "synthetic-secret-hold" {
			return nil
		}
		note("send_held")
		for {
			if _, err := os.Stat(filepath.Join(events, "release")); err == nil {
				return nil
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	owner.SetHook(wa.FakeDeliver, delivering)
	owner.SetHook(wa.FakeUpload, func(ctx context.Context) error {
		uploads := owner.Calls().Uploads
		if !bytes.HasPrefix(uploads[len(uploads)-1].Data, []byte("hold")) {
			return nil
		}
		note("upload_held")
		<-ctx.Done()
		note("upload_cancelled")
		return ctx.Err()
	})
	newOwner = func(ownerDeps) (*ownerHandle, error) { return &ownerHandle{owner: owner}, nil }
	code := run(args, os.Stdin, os.Stdout, os.Stderr, nil)
	calls := owner.Calls()
	note("sends=" + strconv.Itoa(len(calls.Deliveries)) + " uploads=" + strconv.Itoa(len(calls.Uploads)))
	return code
}

func TestSendStdioProtocolAuditAndShutdown(t *testing.T) {
	const (
		message = "synthetic-secret-message"
		caption = "synthetic-secret-caption"
		name    = "synthetic-secret-name.pdf"
		held    = "synthetic-secret-held.pdf"
		content = "synthetic-secret-file-bytes"
	)
	for _, level := range []string{"debug", "info"} {
		t.Run(level, func(t *testing.T) {
			dir, events := privateDir(t), t.TempDir()
			outbox := filepath.Join(dir, "outbox")
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			child := exec.CommandContext(ctx, os.Args[0], "stdio", "--data-dir", dir, "--log-level", level, "--send-allowed-recipients", sendChildPhone)
			child.Env = append(os.Environ(), sendChildEvents+"="+events)
			stdin, err := child.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			stdout, err := child.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			var stderr bytes.Buffer
			child.Stderr = &stderr
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = child.Process.Kill() }()
			type outputLine struct {
				data []byte
				err  error
			}
			lines := make(chan outputLine, 1)
			go func() {
				defer close(lines)
				out := bufio.NewReader(stdout)
				for {
					line, err := out.ReadBytes('\n')
					select {
					case lines <- outputLine{line, err}:
					case <-ctx.Done():
						return
					}
					if err != nil {
						return
					}
				}
			}()
			write := func(frame string) {
				t.Helper()
				if _, err := io.WriteString(stdin, frame+"\n"); err != nil {
					t.Fatal(err)
				}
			}
			parseReply := func(line outputLine, id int) string {
				t.Helper()
				var m struct {
					JSONRPC string
					ID      int
					Result  json.RawMessage
				}
				if line.err != nil || json.Unmarshal(line.data, &m) != nil || m.JSONRPC != "2.0" || m.ID != id || len(m.Result) == 0 {
					t.Fatalf("stdout line %q, %v; want the result for %d", line.data, line.err, id)
				}
				return string(m.Result)
			}
			reply := func(id int) string {
				t.Helper()
				return parseReply(<-lines, id)
			}
			call := func(id int, tool string, arguments map[string]any) {
				t.Helper()
				frame, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": "tools/call",
					"params": map[string]any{"name": tool, "arguments": arguments}})
				if err != nil {
					t.Fatal(err)
				}
				write(string(frame))
			}
			exchange := func(id int, tool string, arguments map[string]any) string {
				t.Helper()
				call(id, tool, arguments)
				return reply(id)
			}
			isBusy := func(result string) bool {
				var r struct {
					IsError           bool
					StructuredContent struct{ Error struct{ Code string } }
				}
				return json.Unmarshal([]byte(result), &r) == nil && r.IsError && r.StructuredContent.Error.Code == "busy"
			}
			nextID := 2
			// Reading a reply can beat the release of the previous tool credit. A busy refusal
			// means no attempt reached the fake session; never retry any other result.
			whenReady := func(tool string, args map[string]any) string {
				for range 50 {
					id := nextID
					nextID++
					if got := exchange(id, tool, args); !isBusy(got) {
						return got
					}
				}
				t.Fatalf("%s stayed busy after 50 requests", tool)
				return ""
			}
			// A held call either reaches the fake session or is refused before admission.
			startHeld := func(tool string, args map[string]any, marker string) int {
				path := filepath.Join(events, marker)
				tick := time.NewTicker(5 * time.Millisecond)
				defer tick.Stop()
				deadline := time.NewTimer(10 * time.Second)
				defer deadline.Stop()
				for range 50 {
					id := nextID
					nextID++
					call(id, tool, args)
					for waiting := true; waiting; {
						select {
						case line := <-lines:
							if got := parseReply(line, id); !isBusy(got) {
								t.Fatalf("%s returned before %s: %s", tool, marker, got)
							}
							waiting = false
						case <-tick.C:
							if _, err := os.Stat(path); err == nil {
								return id
							}
						case <-deadline.C:
							t.Fatalf("no %s from the child", marker)
						}
					}
				}
				t.Fatalf("%s stayed busy before %s", tool, marker)
				return 0
			}
			write(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`)
			reply(1)
			write(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
			for file, body := range map[string]string{name: content, held: "hold " + content} {
				if err := os.WriteFile(filepath.Join(outbox, file), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			text := func(recipient, body string) map[string]any {
				return map[string]any{"recipient": recipient, "message": body}
			}
			file := func(file string) map[string]any {
				return map[string]any{"recipient": sendChildPhone, "media_path": filepath.Join(outbox, file), "caption": caption}
			}
			if got := whenReady("send_message", text(sendChildPhone, message)); !strings.Contains(got, `"sent":true`) {
				t.Fatalf("send_message = %s", got)
			}
			if got := whenReady("send_file", file(name)); !strings.Contains(got, `"media_type":"document"`) {
				t.Fatalf("send_file = %s", got)
			}
			if got := whenReady("send_message", text("491511000009", message)); !strings.Contains(got, `"not_permitted"`) {
				t.Fatalf("refused = %s", got)
			}

			// During a send a read is refused as busy; afterwards it works.
			heldID := startHeld("send_message", text(sendChildPhone, "synthetic-secret-hold"), "send_held")
			readID := nextID
			nextID++
			if got := exchange(readID, "list_chats", map[string]any{}); !isBusy(got) {
				t.Fatalf("a read during a send = %s", got)
			}
			if err := os.WriteFile(filepath.Join(events, "release"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if got := reply(heldID); !strings.Contains(got, `"sent":true`) {
				t.Fatalf("held send = %s", got)
			}
			if got := whenReady("list_chats", map[string]any{}); strings.Contains(got, `"isError":true`) {
				t.Fatalf("a read after the send = %s", got)
			}

			// A shutdown during an upload cancels it.
			startHeld("send_file", file(held), "upload_held")
			start := time.Now()
			if err := stdin.Close(); err != nil {
				t.Fatal(err)
			}
			// Whatever else reaches stdout is protocol too.
			for record := range lines {
				if record.err != nil && record.err != io.EOF {
					t.Fatal(record.err)
				}
				line := bytes.TrimSpace(record.data)
				if len(line) != 0 && (!json.Valid(line) || !bytes.Contains(line, []byte(`"jsonrpc":"2.0"`))) {
					t.Errorf("stdout holds %q", line)
				}
			}
			if err := child.Wait(); err != nil || time.Since(start) > 5*time.Second {
				t.Fatalf("exit %v after %v: %s", err, time.Since(start), stderr.String())
			}
			recorded, err := os.ReadFile(filepath.Join(events, "steps"))
			if err != nil {
				t.Fatal(err)
			}
			// The MCP session's stop ends the call before the owner is stopped, and nothing was sent after it.
			steps := strings.Split(string(recorded), "\n")
			cancelled, stopped := slices.Index(steps, "upload_cancelled"), slices.Index(steps, "owner_stop")
			if cancelled < 0 || stopped < cancelled || !slices.Contains(steps, "sends=3 uploads=2") {
				t.Errorf("steps = %q", steps)
			}
			if entries, err := os.ReadDir(filepath.Join(dir, "send-work")); err != nil || len(entries) != 0 {
				t.Errorf("working files left: %v, %v", entries, err)
			}
			requireReleasedLock(t, dir)

			got := stderr.String()
			// One event for each of the five attempts; the refused read is not a send. A send refused as busy and
			// made again writes its own event too, and how often that happens depends on timing.
			attempts := 0
			for line := range strings.SplitSeq(got, "\n") {
				if strings.Contains(line, "event=send_attempt") && !strings.Contains(line, "outcome=not_sent reason=busy ") {
					attempts++
				}
			}
			if attempts != 5 {
				t.Errorf("%d audit events besides busy refusals, want 5:\n%s", attempts, got)
			}
			for _, want := range []string{
				"tool=send_message recipient_kind=phone outcome=sent reason=ok media_type=none",
				"tool=send_file recipient_kind=phone outcome=sent reason=ok media_type=document",
				"tool=send_message recipient_kind=phone outcome=not_sent reason=not_permitted media_type=none",
				"tool=send_file recipient_kind=phone outcome=not_sent reason=cancelled media_type=document",
			} {
				if !strings.Contains(got, want) {
					t.Errorf("stderr lacks %q:\n%s", want, got)
				}
			}
			for _, value := range []string{sendChildPhone, "491511000009", message, caption, name, held, content, "synthetic-secret"} {
				if strings.Contains(got, value) {
					t.Errorf("stderr at %s holds %q:\n%s", level, value, got)
				}
			}
			// A configured path is dumped at debug level at most.
			if level == "info" && strings.Contains(got, "outbox") {
				t.Errorf("stderr at info names the outbox:\n%s", got)
			}
		})
	}
}
