package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExport(t *testing.T) {
	data, vault := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(vault, ".obsidian"), 0700); err != nil {
		t.Fatal(err)
	}
	s, err := openStore(filepath.Join(data, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.file.Close()
	for _, c := range []Command{
		{Action: "todo", Text: "compute"},
		{Action: "claim", Task: 1, Version: 1, Text: "private claim"},
		{Action: "done", Task: 1, Version: 2, Text: "private result"},
		{Action: "chat", Folder: data, Text: "private chat"},
		{Action: "memory", Text: "first line\nsecond line"},
		{Action: "todo", Text: "review"},
		{Action: "note", Task: 6, Version: 6, Text: "private note"},
	} {
		c.Actor = "claude"
		if _, err = s.append(c); err != nil {
			t.Fatal(err)
		}
	}
	if err = exportVault(data, vault); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(vault, "Memmoria", "Overview.md")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"[x] compute", "[ ] review", "first line\n  second line"} {
		if !strings.Contains(string(b), part) {
			t.Fatal(string(b))
		}
	}
	if strings.Contains(string(b), "private") {
		t.Fatal(string(b))
	}
	if err = os.WriteFile(path, []byte("personal"), 0600); err != nil {
		t.Fatal(err)
	}
	if exportVault(data, vault) == nil {
		t.Fatal("overwrote personal note")
	}
}
