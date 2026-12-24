package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDirectedSignals(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "events.jsonl")
	open := func() *Store {
		s, err := openStore(path)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	send := func(from, action, target, body string, want int) {
		t.Helper()
		if _, err := s.append(Command{Actor: from, Action: action, Target: target, Text: body}); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("GET", "http://"+addr+"/signals", nil)
		req.Header.Set("X-Memmoria-Actor", "dev")
		rec := httptest.NewRecorder()
		s.handler().ServeHTTP(rec, req)
		var got signal
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Latest != want || strings.Contains(rec.Body.String(), "private") {
			t.Fatal(rec.Body.String())
		}
	}
	send("dev", "join", "#room", "room", 0)
	send("other", "chat", "#room", "private @dev-test email@dev", 0)
	send("dev", "chat", "#room", "@dev", 0)
	send("other", "chat", "#other", "@dev. private", 4)
	send("dev", "ack", "", "3", 4)
	send("dev", "ack", "", "4", 0)
	send("other", "dm", "dev", "private", 7)
	s.file.Close()
	s = open()
	defer s.file.Close()
	send("other", "chat", "#room", "more", 7)
	routePath := filepath.Join(dir, "binding.json")
	if err := saveRoute(routePath, route{Thread: "00000000-0000-0000-0000-000000000001"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	calls := 0
	failure := errors.New("queue unavailable")
	queue := func(r route, msg string) error {
		calls++
		if strings.Contains(msg, "private") || !strings.Contains(msg, "MEMMORIA_ACTOR=dev") {
			t.Fatal(msg)
		}
		if calls == 1 {
			return failure
		}
		return nil
	}
	if err := s.deliverNotification(routePath, "dev", now, queue); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	run := func(offset time.Duration, want int) {
		t.Helper()
		if err := s.deliverNotification(routePath, "dev", now.Add(offset), queue); err != nil || calls != want {
			t.Fatal(err, calls)
		}
	}
	run(time.Second, 1)
	run(cooldown, 2)
	run(cooldown*2, 2)
	send("other", "dm", "dev", "private", 9)
	send("other", "dm", "dev", "private", 10)
	run(cooldown+time.Second, 2)
	run(cooldown*2, 3)
	run(cooldown*3, 3)
	if s.get("dev").direct != 10 {
		t.Fatal("delivery cleared inbox")
	}
}

func TestChannelProtocol(t *testing.T) {
	var output bytes.Buffer
	init := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`
	ping := `{"jsonrpc":"2.0","id":2,"method":"ping"}`
	if err := serveChannel(strings.NewReader(init+"\n"+ping+"\n"), &output, "claude", nil); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"claude/channel", "2025-06-18", `"id":2`} {
		if !strings.Contains(output.String(), part) {
			t.Fatal(output.String())
		}
	}
	output.Reset()
	enc := json.NewEncoder(&output)
	now := time.Now()
	s := signal{Directory: t.TempDir(), Latest: 4}
	c := channelState{}
	if err := c.update("claude", s, now, enc); err != nil {
		t.Fatal(err)
	}
	if output.Len() != 0 {
		t.Fatal("replayed existing messages")
	}
	other := channelState{}
	if err := other.update("claude", s, now, enc); err == nil {
		t.Fatal("duplicate listener")
	}
	s.Latest = 5
	if err := c.update("claude", s, now, enc); err != nil {
		t.Fatal(err)
	}
	c.lock.Close()
	if err := other.update("claude", s, now.Add(cooldown), enc); err != nil {
		t.Fatal(err)
	}
	defer other.lock.Close()
	if strings.Count(output.String(), "notifications/claude/channel") != 1 || !strings.Contains(output.String(), `"event_id":"5"`) {
		t.Fatal(output.String())
	}
}

func TestQueueArgs(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "codex")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$CAPTURE\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("CAPTURE", bin+".args")
	for _, resume := range []bool{false, true} {
		if err := queueCodex(route{Thread: "00000000-0000-0000-0000-000000000001", Resume: resume}, "read inbox"); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(bin + ".args")
		expected := "queue\n--thread\n00000000-0000-0000-0000-000000000001\n--message\nread inbox\n"
		if resume {
			expected += "--resume\n"
		}
		if err != nil || string(b) != expected {
			t.Fatal(err, string(b))
		}
	}
}

func TestOpenCodeQueue(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
case "$2" in
 session.list) echo '{"data":[{"id":"ses_demo"}]}' ;;
 session.get) echo '{"data":{"id":"ses_demo"}}' ;;
 session.prompt) printf '%s' "$6" > "$CAPTURE"; echo '{"data":{"sessionID":"ses_demo","id":"msg_demo"}}' ;;
 *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "opencode"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("CAPTURE", filepath.Join(dir, "payload"))
	id, err := resolveOpenCode("")
	if err != nil || id != "ses_demo" {
		t.Fatal(id, err)
	}
	for _, resume := range []bool{false, true} {
		if err := queueOpenCode(route{Thread: id, Resume: resume}, "notice"); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(os.Getenv("CAPTURE"))
		var got struct {
			Text, Delivery string
			Resume         *bool
		}
		if err != nil || json.Unmarshal(b, &got) != nil || got.Text != "notice" || got.Delivery != "queue" || got.Resume == nil || *got.Resume != resume {
			t.Fatal(string(b), err)
		}
	}
	if queueOpenCode(route{Thread: "ses_other"}, "notice") == nil {
		t.Fatal("mismatched receipt")
	}
}
