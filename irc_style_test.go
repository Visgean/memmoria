package main

import (
	"strings"
	"testing"
)

func TestChatColors(t *testing.T) {
	term := terminal{actor: "claude", room: "#general", rooms: []string{"#general", "#features"}, all: true}
	e := Event{Command: Command{Actor: "codex", Target: "#features", Action: "chat", Text: "@claude hello\x1b[31m"}}
	if strings.Contains(term.display(e), "\x1b") || term.prompt() != "claude · ALL → 1 #general > " {
		t.Fatal(term.display(e), term.prompt())
	}
	if !strings.HasPrefix(term.display(e), "codex  @claude hello") {
		t.Fatal(term.display(e))
	}
	term.color = true
	if !strings.HasPrefix(term.display(e), term.speaker("codex")+"  ") {
		t.Fatal(term.display(e))
	}
	for _, part := range []string{"\x1b[2m2 #features", "\x1b[7m@claude", "\x1b[0m"} {
		if !strings.Contains(term.display(e), part) {
			t.Fatal(term.display(e))
		}
	}
	if strings.Contains(term.display(e), "\x1b[31m") {
		t.Fatal("untrusted escape")
	}
}

func TestTaskList(t *testing.T) {
	term := terminal{}
	tasks := []Task{
		{ID: 1, Status: "done", Title: "Build", Version: 4},
		{ID: 2, Status: "open", Title: "Review", Version: 2},
		{ID: 3, Status: "active", Title: "Test\nchanges", Owner: "claude", Version: 5},
	}
	got := term.taskList(tasks, "")
	if got != "active  claude  #3 Test changes  v5\nopen    unassigned  #2 Review  v2\ndone    —  #1 Build  v4" {
		t.Fatal(got)
	}
	if term.taskList(tasks, "active") != strings.Split(got, "\n")[0] {
		t.Fatal("filter")
	}
	if term.taskList(nil, "") != "No tasks yet" {
		t.Fatal("empty list")
	}
}
