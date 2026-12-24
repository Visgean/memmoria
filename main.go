package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"
)

//go:embed index.html
var page []byte

//go:embed GUIDE.md
var guide string

var addr = "127.0.0.1:7483"

func (s *Store) handler() http.Handler {
	mux := http.NewServeMux()
	s.networkRoutes(mux)
	s.recallRoutes(mux)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(page)
	})
	mux.HandleFunc("GET /tasks", func(w http.ResponseWriter, r *http.Request) {
		s.Lock()
		tasks := make([]Task, 0, len(s.tasks))
		for _, t := range s.tasks {
			tasks = append(tasks, t)
		}
		s.Unlock()
		sort.Slice(tasks, func(i, j int) bool { return tasks[i].Version > tasks[j].Version })
		respond(w, tasks)
	})
	mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) {
		after := 0
		if v := r.URL.Query().Get("after"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				http.Error(w, "invalid cursor", 400)
				return
			}
			after = n
		}
		s.Lock()
		events := s.events[min(after, len(s.events)):]
		s.Unlock()
		q := r.URL.Query()
		if q.Has("folder") && q.Get("folder") == "" {
			http.Error(w, "missing folder", 400)
			return
		}
		room := q.Get("folder")
		if q.Has("channel") {
			room = q.Get("channel")
		}
		peer := q.Get("dm")
		actor := r.Header.Get("X-Memmoria-Actor")
		visible := []Event{}
		for _, e := range events {
			if q.Get("live") == "1" {
				if e.Action == "chat" || e.Action == "dm" && (actor == e.Actor || actor == e.Target) {
					visible = append(visible, e)
				}
				continue
			}
			if peer != "" {
				if e.Action == "dm" && ((actor == e.Actor && peer == e.Target) || (actor == e.Target && peer == e.Actor)) {
					visible = append(visible, e)
				}
				continue
			}
			if e.Action == "dm" || e.Action == "ack" || e.Action == "register" {
				continue
			}
			if room != "" && (e.Action != "chat" || e.room() != room) {
				continue
			}
			visible = append(visible, e)
		}
		respond(w, visible)
	})
	mux.HandleFunc("POST /events", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "expected application/json", 415)
			return
		}
		var c Command
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		d.DisallowUnknownFields()
		if d.Decode(&c) != nil || d.Decode(new(any)) != io.EOF {
			http.Error(w, "invalid command", 400)
			return
		}
		e, err := s.append(c)
		if err != nil {
			status := 400
			if errors.Is(err, conflict) {
				status = 409
			}
			if errors.Is(err, unavailable) || errors.Is(err, dbFailure) {
				status = 500
				log.Print(err)
			}
			http.Error(w, err.Error(), status)
			return
		}
		respond(w, e)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != addr || r.Header.Get("Origin") != "" && r.Header.Get("Origin") != "http://"+addr {
			http.Error(w, "local requests only", 403)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		s.presence(r)
		mux.ServeHTTP(w, r)
	})
}
func respond(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

const usage = `memmoria serve [directory]
memmoria notify codex [THREAD_UUID] [--resume]
memmoria notify opencode [SESSION_ID] [--resume]
memmoria notify status|off [codex|opencode]
memmoria claude [CLAUDE_OPTIONS]
memmoria export DATA_DIRECTORY OBSIDIAN_VAULT
memmoria guide | irc [CHANNEL_OR_FOLDER]
memmoria whoami | register | who | channels
memmoria join|leave NAME_OR_PATH
memmoria say [-c NAME_OR_PATH] "message"
memmoria history [NAME_OR_PATH]
memmoria dm NAME ["message"]
memmoria unread | ack THROUGH_ID | watch | wait
memmoria recall [--actor NAME] [--channel ROOM] [--task ID] [--kind ACTION] [--since YYYY-MM-DD] [--limit N] [--keyword] [--distill] "query"
memmoria recall --status
memmoria tasks | events [after]
memmoria chat [read|watch [after]]   (current directory or MEMMORIA_FOLDER)
memmoria chat send "message"
memmoria todo|memory "text"
memmoria claim|note|release|done|reopen|database TASK VERSION "text or database name"`

func main() {
	log.SetFlags(0)
	args := os.Args[1:]
	if len(args) == 0 {
		fmt.Println(usage)
		return
	}
	switch args[0] {
	case "notify", "claude", "claude-channel":
		if err := notificationCommand(args); err != nil {
			log.Fatal(err)
		}
		return
	}
	if args[0] == "guide" {
		fmt.Print(guide)
		return
	}
	if args[0] == "export" {
		if len(args) != 3 {
			log.Fatal(usage)
		}
		if err := exportVault(args[1], args[2]); err != nil {
			log.Fatal(err)
		}
		return
	}
	if args[0] == "serve" && len(args) <= 2 {
		dir := "data"
		if len(args) == 2 {
			dir = args[1]
		}
		path, err := filepath.Abs(dir)
		if err != nil {
			log.Fatal(err)
		}
		if err = os.MkdirAll(path, 0700); err != nil {
			log.Fatal(err)
		}
		s, err := openStore(filepath.Join(path, "events.jsonl"))
		if err != nil {
			log.Fatal(err)
		}
		s.recall, err = openRecall(path, embeddingModel)
		if err != nil {
			log.Printf("recall unavailable: %v", err)
		} else {
			go s.recall.run(s)
		}
		server := http.Server{Addr: addr, Handler: s.handler(), ReadTimeout: 10 * time.Second, WriteTimeout: 65 * time.Second}
		log.Printf("http://%s  %s", addr, path)
		go s.dispatchNotifications(filepath.Join(path, "notifications"))
		log.Fatal(server.ListenAndServe())
	}
	if err := client(args); err != nil {
		log.Fatal(err)
	}
}

func number(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		log.Fatal(usage)
	}
	return n
}

func client(args []string) error {
	base := "http://" + addr
	actor := identity()
	h := http.Client{Timeout: 30 * time.Second, Transport: agentTransport{actor}}
	if args[0] == "recall" {
		h.Timeout = 60 * time.Second
		return recallCLI(&h, base, args[1:])
	}
	if handled, err := messaging(&h, base, actor, args); handled {
		return err
	}
	var res *http.Response
	var err error
	switch {
	case args[0] == "chat":
		var folder string
		folder, err = chatFolder()
		if err != nil {
			return err
		}
		if len(args) == 3 && args[1] == "send" {
			c := Command{Actor: actor, Action: "chat", Folder: folder, Text: args[2]}
			b, _ := json.Marshal(c)
			res, err = h.Post(base+"/events", "application/json", bytes.NewReader(b))
			if err != nil {
				return err
			}
		} else {
			if len(args) > 3 || len(args) > 1 && args[1] != "read" && args[1] != "watch" {
				return errors.New(usage)
			}
			after := 0
			if len(args) == 3 {
				after = number(args[2])
			}
			return readChat(&h, base, folder, after, len(args) > 1 && args[1] == "watch", os.Stdout)
		}
	case args[0] == "tasks" && len(args) == 1:
		res, err = h.Get(base + "/tasks")
	case args[0] == "events" && len(args) <= 2:
		after := 0
		if len(args) == 2 {
			after = number(args[1])
		}
		res, err = h.Get(fmt.Sprintf("%s/events?after=%d", base, after))
	case len(args) == 2 || len(args) == 4:
		c := Command{Actor: actor, Action: args[0], Text: args[len(args)-1]}
		if len(args) == 4 {
			c.Task = number(args[1])
			c.Version = number(args[2])
		}
		b, _ := json.Marshal(c)
		res, err = h.Post(base+"/events", "application/json", bytes.NewReader(b))
	default:
		return errors.New(usage)
	}
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		b, _ := io.ReadAll(res.Body)
		return fmt.Errorf("%s %s", res.Status, b)
	}
	_, err = io.Copy(os.Stdout, res.Body)
	return err
}

func chatFolder() (string, error) {
	dir := os.Getenv("MEMMORIA_FOLDER")
	if dir == "" {
		dir = "."
	}
	return resolveFolder(dir)
}
func resolveFolder(dir string) (string, error) {
	path, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("chat requires a directory")
	}
	return path, nil
}

func readChat(h *http.Client, base, folder string, after int, watch bool, out io.Writer) error {
	enc := json.NewEncoder(out)
	for {
		res, err := h.Get(fmt.Sprintf("%s/events?folder=%s&after=%d", base, url.QueryEscape(folder), after))
		if err != nil {
			return err
		}
		if res.StatusCode != 200 {
			res.Body.Close()
			return errors.New(res.Status)
		}
		var messages []Event
		err = json.NewDecoder(res.Body).Decode(&messages)
		res.Body.Close()
		if err != nil {
			return err
		}
		if !watch {
			return enc.Encode(messages)
		}
		for _, e := range messages {
			if err := enc.Encode(e); err != nil {
				return err
			}
			after = e.ID
		}
		time.Sleep(2 * time.Second)
	}
}
