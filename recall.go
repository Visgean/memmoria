package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const embeddingModel = "qwen3-embedding:4b"
const ollamaURL = "http://127.0.0.1:11434"

type recallIndex struct {
	transport   http.RoundTripper
	db          *sql.DB
	model       string
	endpoint    string
	mu          sync.Mutex
	through     int
	initialized bool
}

func openRecall(dir, model string) (*recallIndex, error) {
	path := filepath.Join(dir, "recall.sqlite")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = f.Close(); err != nil {
		return nil, err
	}
	uri := url.URL{Scheme: "file", Path: path}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	// The journal is authoritative. Rebuild the text index on startup, preserving
	// only cached vectors whose source and model still match.
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS chunks(
 id INTEGER PRIMARY KEY, event INTEGER, actor TEXT, kind TEXT, room TEXT,
 task INTEGER, stamp TEXT, body TEXT, model TEXT, vec BLOB);
 CREATE VIRTUAL TABLE IF NOT EXISTS keywords USING fts5(body, tokenize='unicode61 remove_diacritics 2');
 CREATE INDEX IF NOT EXISTS pending ON chunks(id) WHERE vec IS NULL;`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &recallIndex{db: db, model: model, endpoint: ollamaURL}, nil
}

func splitText(text string) []string {
	const size = 1400
	var parts []string
	r := []rune(strings.ToValidUTF8(text, " "))
	for len(r) > size {
		end := size
		for end > size*3/4 && !unicode.IsSpace(r[end]) {
			end--
		}
		if end == size*3/4 {
			end = size
		}
		parts = append(parts, string(r[:end]))
		r = r[end-120:]
	}
	if len(r) > 0 {
		parts = append(parts, string(r))
	}
	return parts
}

func (idx *recallIndex) syncJournal(s *Store) error {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	s.Lock()
	events := s.events[idx.through:]
	s.Unlock()
	if idx.initialized && len(events) == 0 {
		return nil
	}
	tx, err := idx.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if !idx.initialized {
		if _, err = tx.Exec("DELETE FROM keywords"); err != nil {
			return err
		}
	}
	for _, e := range events {
		switch e.Action {
		case "memory", "chat", "todo", "claim", "release", "reopen", "done", "note":
		default:
			continue
		}
		task := e.Task
		if e.Action == "todo" {
			task = e.ID
		}
		stamp := e.At.Format(time.RFC3339Nano)
		for i, body := range splitText(e.Text) {
			// Events are capped at 1 MiB, far below 65536 chunks.
			id := int64(e.ID)<<16 | int64(i)
			_, err = tx.Exec(`INSERT INTO chunks(id,event,actor,kind,room,task,stamp,body,model)
 VALUES (?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET
 actor=excluded.actor,kind=excluded.kind,room=excluded.room,task=excluded.task,
 stamp=excluded.stamp,body=excluded.body,model=excluded.model,
 vec=CASE WHEN chunks.body=excluded.body AND chunks.model=excluded.model THEN chunks.vec END`,
				id, e.ID, e.Actor, e.Action, e.room(), task, stamp, body, idx.model)
			if err != nil {
				return err
			}
			if _, err = tx.Exec("INSERT INTO keywords(rowid,body) VALUES(?,?)", id, body); err != nil {
				return err
			}
		}
	}
	if !idx.initialized {
		if _, err = tx.Exec("DELETE FROM chunks WHERE id NOT IN (SELECT rowid FROM keywords)"); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err == nil {
		idx.through += len(events)
		idx.initialized = true
	}
	return err
}

func (idx *recallIndex) ollama(ctx context.Context, path string, input, output any) error {
	b, err := json.Marshal(input)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", idx.endpoint+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	h := http.Client{Transport: idx.transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := h.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return fmt.Errorf("Ollama %s: %s", path, res.Status)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(output)
}

func (idx *recallIndex) embed(ctx context.Context, text []string, keepAlive string) ([][]float32, error) {
	var response struct{ Embeddings [][]float32 }
	err := idx.ollama(ctx, "/api/embed", map[string]any{"model": idx.model, "input": text, "keep_alive": keepAlive, "options": map[string]int{"num_ctx": 2048}}, &response)
	if err != nil {
		return nil, err
	}
	v := response.Embeddings
	if len(v) != len(text) {
		return nil, fmt.Errorf("wrong embedding count")
	}
	for _, row := range v {
		var length float64
		for _, x := range row {
			length += float64(x) * float64(x)
		}
		if length == 0 || len(row) != len(v[0]) {
			return nil, fmt.Errorf("invalid embedding")
		}
		norm := float32(math.Sqrt(length))
		for j := range row {
			row[j] /= norm
		}
	}
	return v, nil
}

const batchSize = 8

func (idx *recallIndex) batch(ctx context.Context, through int) (int, error) {
	rows, err := idx.db.QueryContext(ctx, "SELECT id,body FROM chunks WHERE vec IS NULL AND event <= ? ORDER BY id LIMIT ?", through, batchSize+1)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var ids []int64
	var text []string
	for rows.Next() {
		var id int64
		var body string
		if err = rows.Scan(&id, &body); err != nil {
			return 0, err
		}
		ids = append(ids, id)
		text = append(text, body)
	}
	if err = rows.Err(); err != nil || len(ids) == 0 {
		return 0, err
	}
	// One extra row tells us whether the model is needed for another request.
	keepAlive := "0s"
	if len(ids) > batchSize {
		ids, text = ids[:batchSize], text[:batchSize]
		keepAlive = "1m"
	}
	vectors, err := idx.embed(ctx, text, keepAlive)
	if err != nil {
		return 0, err
	}
	tx, err := idx.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	for i, v := range vectors {
		var buf bytes.Buffer
		if err = binary.Write(&buf, binary.LittleEndian, v); err != nil {
			return 0, err
		}
		if _, err = tx.Exec("UPDATE chunks SET vec=? WHERE id=?", buf.Bytes(), ids[i]); err != nil {
			return 0, err
		}
	}
	return len(ids), tx.Commit()
}

const embeddingInterval = 30 * time.Minute

func nextEmbeddingRun(now time.Time) time.Time {
	return now.Truncate(embeddingInterval).Add(embeddingInterval)
}

func (idx *recallIndex) embedPending(s *Store) error {
	if err := idx.syncJournal(s); err != nil {
		return err
	}
	// Freeze the batch so an active chat can't keep the GPU busy indefinitely.
	idx.mu.Lock()
	through := idx.through
	idx.mu.Unlock()
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		n, err := idx.batch(ctx, through)
		cancel()
		if err != nil || n < batchSize {
			return err
		}
	}
}

func (idx *recallIndex) run(s *Store) {
	// Searches also sync the keyword index on demand, without triggering a batch.
	if err := idx.syncJournal(s); err != nil {
		log.Printf("recall startup: %v", err)
	}
	for {
		time.Sleep(time.Until(nextEmbeddingRun(time.Now())))
		if err := idx.embedPending(s); err != nil {
			log.Printf("recall indexing: %v; retrying next half hour", err)
		}
	}
}

type match struct {
	ID      int     `json:"id"`
	Actor   string  `json:"actor"`
	Kind    string  `json:"kind"`
	Channel string  `json:"channel,omitempty"`
	Task    int     `json:"task,omitempty"`
	At      string  `json:"at"`
	Text    string  `json:"text"`
	Score   float64 `json:"score"`
}
type searchResult struct {
	Suggestions []suggestion `json:"suggestions,omitempty"`
	Warning     string       `json:"warning,omitempty"`
	Mode        string       `json:"mode"`
	Matches     []match      `json:"matches"`
}

var words = regexp.MustCompile(`[\p{L}\p{N}]+`)

func dot(v []float32, blob []byte) float64 {
	if len(v)*4 != len(blob) {
		return 0
	}
	var score float64
	for i, x := range v {
		score += float64(x) * float64(math.Float32frombits(binary.LittleEndian.Uint32(blob[i*4:])))
	}
	return score
}

func (idx *recallIndex) search(ctx context.Context, q url.Values, limit int) (searchResult, error) {
	result := searchResult{Mode: "keyword", Matches: []match{}}
	query := strings.TrimSpace(q.Get("q"))
	var v []float32
	var ready bool
	if err := idx.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM chunks WHERE vec IS NOT NULL)").Scan(&ready); err != nil {
		return result, err
	}
	if ready && q.Get("mode") != "keyword" {
		timeout, cancel := context.WithTimeout(ctx, 45*time.Second)
		vectors, err := idx.embed(timeout, []string{"Instruct: Retrieve relevant project memories, decisions and task history for this query\nQuery: " + query}, "5m")
		cancel()
		if err == nil {
			v = vectors[0]
			result.Mode = "hybrid"
		} else {
			result.Warning = "Ollama embeddings unavailable. Showing keyword matches."
		}
	}
	tokens := words.FindAllString(query, 48)
	if len(tokens) == 0 {
		return result, nil
	}
	for i, token := range tokens {
		tokens[i] = `"` + token + `"`
	}
	filters := ""
	args := []any{strings.Join(tokens, " OR ")}
	for _, f := range []struct{ key, column string }{{"actor", "actor"}, {"kind", "kind"}, {"channel", "room"}, {"task", "task"}, {"since", "stamp"}} {
		if value := q.Get(f.key); value != "" {
			op := "="
			if f.key == "since" {
				op = ">="
			}
			filters += " AND c." + f.column + op + "?"
			args = append(args, value)
		}
	}
	if len(v) == 0 {
		filters += " AND k.id IS NOT NULL"
	}
	rows, err := idx.db.QueryContext(ctx, `WITH k AS MATERIALIZED
 (SELECT rowid id,rank FROM keywords WHERE keywords MATCH ?)
 SELECT c.event,c.actor,c.kind,c.room,c.task,c.stamp,c.body,c.vec,k.rank
 FROM chunks c LEFT JOIN k ON c.id=k.id WHERE 1=1`+filters, args...)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	best := map[int]match{}
	for rows.Next() {
		var hit match
		var blob sql.RawBytes
		var rank sql.NullFloat64
		if err = rows.Scan(&hit.ID, &hit.Actor, &hit.Kind, &hit.Channel, &hit.Task, &hit.At, &hit.Text, &blob, &rank); err != nil {
			return result, err
		}
		score := dot(v, blob)
		if rank.Valid {
			score += 0.18 * math.Log1p(-rank.Float64)
		} else if score < 0.45 {
			continue
		}
		hit.Score = score
		if old, ok := best[hit.ID]; !ok || old.Score < hit.Score {
			best[hit.ID] = hit
		}
	}
	if err = rows.Err(); err != nil {
		return result, err
	}
	for _, hit := range best {
		result.Matches = append(result.Matches, hit)
	}
	sort.Slice(result.Matches, func(i, j int) bool {
		a, b := result.Matches[i], result.Matches[j]
		if a.Score == b.Score {
			return a.ID > b.ID
		}
		return a.Score > b.Score
	})
	result.Matches = result.Matches[:min(limit, len(result.Matches))]
	return result, nil
}

func (s *Store) recallRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /recall", func(w http.ResponseWriter, r *http.Request) {
		idx := s.recall
		if idx == nil {
			http.Error(w, "recall unavailable", 503)
			return
		}
		q := r.URL.Query()
		if err := idx.syncJournal(s); err != nil {
			log.Print(err)
			http.Error(w, "recall index unavailable", 503)
			return
		}
		if q.Get("status") == "1" {
			var chunks, embedded, events int
			if err := idx.db.QueryRowContext(r.Context(), "SELECT count(*),count(vec),count(distinct event) FROM chunks").Scan(&chunks, &embedded, &events); err != nil {
				http.Error(w, "index error", 500)
				return
			}
			respond(w, map[string]any{"model": idx.model, "events": events, "chunks": chunks, "embedded": embedded, "pending": chunks - embedded, "next_batch": nextEmbeddingRun(time.Now())})
			return
		}
		n := 5
		if val := q.Get("limit"); val != "" {
			n, _ = strconv.Atoi(val)
		}
		if n < 1 || n > 50 || strings.TrimSpace(q.Get("q")) == "" || len(q.Get("q")) > 4096 {
			http.Error(w, "provide a query up to 4096 bytes and a limit of 1–50", 400)
			return
		}
		if since := q.Get("since"); since != "" {
			if _, err := time.Parse(time.DateOnly, since); err != nil {
				http.Error(w, "expected YYYY-MM-DD", 400)
				return
			}
		}
		result, err := idx.search(r.Context(), q, n)
		if err != nil {
			log.Print(err)
			http.Error(w, "recall failed", 500)
			return
		}
		if q.Get("distill") == "1" {
			if n > 5 {
				http.Error(w, "distillation supports up to five results", 400)
				return
			}
			deadline := time.Now().Add(2 * time.Minute)
			if err := http.NewResponseController(w).SetWriteDeadline(deadline.Add(5 * time.Second)); err != nil {
				log.Print(err)
			}
			ctx, cancel := context.WithDeadline(r.Context(), deadline)
			defer cancel()
			idx.preview(ctx, &result)
		}
		respond(w, result)
	})
}

func recallCLI(h *http.Client, base string, args []string) error {
	fs := flag.NewFlagSet("recall", flag.ContinueOnError)
	status := fs.Bool("status", false, "show index progress")
	distill := fs.Bool("distill", false, "preview sourced facts using Gemma locally")
	keyword := fs.Bool("keyword", false, "skip Ollama")
	params := url.Values{}
	for _, key := range []string{"actor", "task", "kind", "since", "limit", "channel"} {
		fs.Func(key, "set "+key, func(val string) error {
			if key == "channel" {
				room, err := roomName(val)
				if err != nil {
					return err
				}
				val = room
			}
			params.Set(key, val)
			return nil
		})
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *status {
		params.Set("status", "1")
	} else {
		if fs.NArg() == 0 {
			return fmt.Errorf("supply a search query or --status")
		}
		params.Set("q", strings.Join(fs.Args(), " "))
		if *distill {
			params.Set("distill", "1")
			h.Timeout = 3 * time.Minute
		}
		if *keyword {
			params.Set("mode", "keyword")
		}
	}
	return requestJSON(h, base+"/recall?"+params.Encode(), nil, nil)
}
