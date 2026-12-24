package main

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func TestHandoff(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	open := func() *Store {
		s, err := openStore(path)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	if _, err := openStore(path); err == nil {
		t.Fatal("second writer")
	}
	write := func(c Command) {
		if _, err := s.append(c); err != nil {
			t.Fatal(err)
		}
	}
	write(Command{Actor: "me", Action: "todo", Task: 0, Version: 0, Text: "compute"})
	results := make(chan error, 2)
	for _, actor := range []string{"claude", "codex"} {
		go func() {
			_, err := s.append(Command{Actor: actor, Action: "claim", Task: 1, Version: 1, Text: "starting"})
			results <- err
		}()
	}
	a, b := <-results, <-results
	if b == nil {
		a, b = b, a
	}
	if a != nil || !errors.Is(b, conflict) {
		t.Fatal(a, b)
	}
	if _, err := s.append(Command{Actor: "me", Action: "database", Task: 1, Version: 2, Text: "../escape"}); err == nil {
		t.Fatal("unsafe name")
	}
	write(Command{Actor: "me", Action: "database", Task: 1, Version: 2, Text: "runs"})
	dbPath := s.tasks[1].Databases["runs"]
	connect := func() *sql.DB {
		db, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatal(err)
		}
		return db
	}
	db := connect()
	if _, err := db.Exec("CREATE TABLE checkpoints(n INTEGER); INSERT INTO checkpoints VALUES(42)"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	write(Command{Actor: "me", Action: "note", Task: 1, Version: 3, Text: "checkpoint"})
	write(Command{Actor: "me", Action: "memory", Task: 0, Version: 0, Text: "shared"})
	write(Command{Actor: "me", Action: "release", Task: 1, Version: 4, Text: "handoff"})
	s.file.Close()
	s = open()
	defer s.file.Close()
	if s.tasks[1].Databases["runs"] != dbPath || s.events[4].Text != "shared" {
		t.Fatal("replay")
	}
	db = connect()
	defer db.Close()
	var n int
	if err := db.QueryRow("SELECT n FROM checkpoints").Scan(&n); err != nil || n != 42 {
		t.Fatal(err, n)
	}
	write(Command{Actor: "codex", Action: "claim", Task: 1, Version: 6, Text: "resume"})
	if _, err := s.append(Command{Actor: "claude", Action: "done", Task: 1, Version: 7, Text: "oops"}); !errors.Is(err, conflict) {
		t.Fatal(err)
	}
	write(Command{Actor: "codex", Action: "done", Task: 1, Version: 7, Text: "finished"})
	write(Command{Actor: "me", Action: "reopen", Task: 1, Version: 8, Text: "more"})
}
