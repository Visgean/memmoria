package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRecallIndex(t *testing.T) {
	dir := t.TempDir()
	s, err := openStore(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.file.Close()
	add := func(c Command) {
		if _, err := s.append(c); err != nil {
			t.Fatal(err)
		}
	}
	add(Command{Actor: "a", Action: "memory", Text: "Příliš many reservations"})
	add(Command{Actor: "b", Action: "todo", Text: "Patch dashboard"})
	add(Command{Actor: "a", Action: "note", Task: 2, Version: 2, Text: "updated typography"})
	add(Command{Actor: "a", Action: "chat", Target: "#room", Text: "open dashboard"})
	add(Command{Actor: "b", Action: "dm", Target: "a", Text: "hidden"})
	add(Command{Actor: "a", Action: "join", Target: "#other", Text: "hidden"})
	var idx *recallIndex
	open := func(model string) {
		idx, err = openRecall(dir, model)
		if err != nil {
			t.Fatal(err)
		}
		s.recall = idx
		if err = idx.syncJournal(s); err != nil {
			t.Fatal(err)
		}
	}
	open("test")
	defer func() { idx.db.Close() }()
	h := http.Client{Transport: localHandler{s.handler()}}
	query := func(text string, want int) {
		t.Helper()
		var result searchResult
		if err := requestJSON(&h, "http://"+addr+"/recall?"+text, nil, &result); err != nil {
			t.Fatal(err)
		}
		if want == 0 && len(result.Matches) == 0 {
			return
		}
		if len(result.Matches) != 1 || result.Matches[0].ID != want {
			t.Fatalf("%s: %+v", text, result)
		}
	}
	query("q=hidden", 0)
	query("q=prilis", 1)
	query("q=dashboard&channel=%23room", 4)
	query("q=dashboard&actor=b", 2)
	query("q=dashboard&kind=todo", 2)
	query("q=typography&task=2", 3)
	query("q=typography&since=2999-01-01", 0)
	query("q=%22%2A%28", 0)
	add(Command{Actor: "b", Action: "memory", Text: strings.Repeat("signál ", 900)})
	query("q=signal", 7)
	var n int
	if err = idx.db.QueryRow("SELECT count(*) FROM chunks WHERE event IN (5,6)").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if _, err = idx.db.Exec("UPDATE chunks SET vec=x'0000803f' WHERE event=1"); err != nil {
		t.Fatal(err)
	}
	idx.db.Close()
	open("test")
	if err = idx.db.QueryRow("SELECT count(vec) FROM chunks").Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	idx.db.Close()
	open("new model")
	if err = idx.db.QueryRow("SELECT count(vec) FROM chunks").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestHybridRecall(t *testing.T) {
	dir := t.TempDir()
	s, err := openStore(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.file.Close()
	for _, text := range []string{"reservations", "dashboard"} {
		if _, err = s.append(Command{Actor: "a", Action: "memory", Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	idx, err := openRecall(dir, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer idx.db.Close()
	if err = idx.syncJournal(s); err != nil {
		t.Fatal(err)
	}
	offline := false
	idx.transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		if offline {
			return nil, context.DeadlineExceeded
		}
		if r.URL.Path == "/api/generate" {
			return fakeResponse(map[string]any{"response": `{"facts":[{"fact":"claimed","event":1},{"fact":"bogus","event":99}]}`})
		}
		var req struct{ Input []string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			return nil, err
		}
		vectors := [][]float32{}
		for _, text := range req.Input {
			if text == "dashboard" {
				vectors = append(vectors, []float32{0, 2})
			} else {
				vectors = append(vectors, []float32{3, 0})
			}
		}
		return fakeResponse(map[string]any{"embeddings": vectors})
	})
	ctx := context.Background()
	if n, err := idx.batch(ctx, idx.through); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	result, err := idx.search(ctx, url.Values{"q": {"locking"}}, 3)
	if err != nil || result.Mode != "hybrid" || len(result.Matches) != 1 || result.Matches[0].ID != 1 {
		t.Fatal(result, err)
	}
	idx.preview(ctx, &result)
	if len(result.Suggestions) != 1 || result.Suggestions[0].Event != 1 {
		t.Fatal(result)
	}
	offline = true
	result, err = idx.search(ctx, url.Values{"q": {"dashboard"}}, 3)
	if err != nil || result.Mode != "keyword" || len(result.Matches) != 1 || result.Matches[0].ID != 2 {
		t.Fatal(result, err)
	}
}
func fakeResponse(v any) (*http.Response, error) {
	b, err := json.Marshal(v)
	return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(b))}, err
}

func TestScheduledEmbedding(t *testing.T) {
	now := time.Date(2026, 12, 24, 10, 29, 59, 0, time.UTC)
	if !nextEmbeddingRun(now).Equal(now.Add(time.Second)) || !nextEmbeddingRun(now.Add(time.Second)).Equal(now.Add(time.Second+30*time.Minute)) {
		t.Fatal("wrong schedule")
	}
	dir := t.TempDir()
	s, err := openStore(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.file.Close()
	idx, err := openRecall(dir, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer idx.db.Close()
	add := func() {
		if _, err := s.append(Command{Actor: "a", Action: "memory", Text: "incoming"}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 16; i++ {
		add()
	}
	var calls []string
	idx.transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		var req struct {
			Input     []string
			KeepAlive string `json:"keep_alive"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		calls = append(calls, req.KeepAlive)
		if len(calls) == 1 {
			add()
			if err := idx.syncJournal(s); err != nil {
				t.Fatal(err)
			}
		}
		vectors := make([][]float32, len(req.Input))
		for i := range vectors {
			vectors[i] = []float32{1}
		}
		return fakeResponse(map[string]any{"embeddings": vectors})
	})
	if err := idx.syncJournal(s); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 0 {
		t.Fatal("keyword sync woke GPU")
	}
	for _, want := range []string{"1m,0s", "1m,0s,0s", "1m,0s,0s"} {
		if err := idx.embedPending(s); err != nil {
			t.Fatal(err)
		}
		if strings.Join(calls, ",") != want {
			t.Fatal(calls)
		}
	}
}
