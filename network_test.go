package main

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestMessaging(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	open := func() *Store {
		s, err := openStore(path)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	send := func(actor, action, target, text string) {
		if _, err := s.append(Command{Actor: actor, Action: action, Target: target, Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	read := func(name, path string) []Event {
		req := httptest.NewRequest("GET", "http://"+addr+path, nil)
		req.Header.Set("X-Memmoria-Actor", name)
		w := httptest.NewRecorder()
		s.handler().ServeHTTP(w, req)
		var events []Event
		if err := json.Unmarshal(w.Body.Bytes(), &events); err != nil {
			t.Fatal(w.Body.String())
		}
		return events
	}
	send("claude", "join", "#features", "#features")
	send("codex", "chat", "#features", "@claude can you check?")
	send("codex", "dm", "claude", "private")
	send("codex", "chat", "#other", "@claude-2 test")
	send("codex", "chat", "#other", "@claude. hello")
	send("claude", "ack", "", "2")
	send("claude", "leave", "#features", "#features")
	send("codex", "chat", "#features", "after leaving")
	s.file.Close()
	s = open()
	defer s.file.Close()
	if events := read("claude", "/inbox?after=0"); len(events) != 2 || events[0].ID != 3 || events[1].ID != 5 {
		t.Fatal(events)
	}
	if events := read("codex", "/inbox?after=0"); len(events) != 0 {
		t.Fatal(events)
	}
	if events := read("claude", "/events?dm=codex"); len(events) != 1 || events[0].ID != 3 {
		t.Fatal(events)
	}
	for _, url := range []string{"/events", "/events?live=1", "/events?dm=claude", "/events?channel=%23features"} {
		for _, e := range read("observer", url) {
			if e.Action == "dm" {
				t.Fatal(url)
			}
		}
	}
	if strings.Contains(string(s.markdown()), "private") {
		t.Fatal("DM exported")
	}
	if _, err := s.append(Command{Actor: "claude", Action: "ack", Text: "9999"}); err == nil {
		t.Fatal("future ack")
	}
}

func TestIdentity(t *testing.T) {
	t.Setenv("MEMMORIA_ACTOR", "")
	t.Setenv("CLAUDECODE", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("CODEX_THREAD_ID", "thread")
	if identity() != "codex" {
		t.Fatal(identity())
	}
	t.Setenv("CLAUDECODE", "1")
	if identity() != "claude" {
		t.Fatal(identity())
	}
	t.Setenv("MEMMORIA_ACTOR", "reviewer")
	if identity() != "reviewer" {
		t.Fatal(identity())
	}
}
