package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestFolderChat(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "alias")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MEMMORIA_FOLDER", link)
	folder, err := chatFolder()
	if err != nil || folder != dir {
		t.Fatal(folder, err)
	}
	path := filepath.Join(dir, "events.jsonl")
	open := func() *Store {
		s, err := openStore(path)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	for _, c := range []Command{
		{Actor: "codex", Action: "chat", Folder: dir, Text: "ready?"},
		{Actor: "claude", Action: "chat", Folder: dir + "/child", Text: "other"},
		{Actor: "me", Action: "memory", Text: "global"},
		{Actor: "claude", Action: "chat", Folder: dir, Text: "yes"},
	} {
		b, _ := json.Marshal(c)
		r := httptest.NewRequest("POST", "http://"+addr+"/events", bytes.NewReader(b))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatal(w.Body.String())
		}
	}
	s.file.Close()
	s = open()
	defer s.file.Close()
	h := http.Client{Transport: localHandler{s.handler()}}
	var out bytes.Buffer
	if err := readChat(&h, "http://"+addr, dir, 1, false, &out); err != nil {
		t.Fatal(err)
	}
	var events []Event
	if err := json.Unmarshal(out.Bytes(), &events); err != nil || len(events) != 1 || events[0].ID != 4 || events[0].Text != "yes" {
		t.Fatal(events, err)
	}
}

type localHandler struct{ http.Handler }

func (h localHandler) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Result(), nil
}
