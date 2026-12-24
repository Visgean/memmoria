package main

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	_ "modernc.org/sqlite"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Command struct {
	Target  string `json:"target,omitempty"`
	Folder  string `json:"folder,omitempty"`
	Actor   string `json:"actor"`
	Action  string `json:"action"`
	Task    int    `json:"task,omitempty"`
	Version int    `json:"version,omitempty"`
	Text    string `json:"text,omitempty"`
}
type Event struct {
	ID int       `json:"id"`
	At time.Time `json:"at"`
	Command
}
type Task struct {
	ID        int               `json:"id"`
	Version   int               `json:"version"`
	Title     string            `json:"title"`
	Status    string            `json:"status"`
	Owner     string            `json:"owner,omitempty"`
	Updated   time.Time         `json:"updated"`
	Databases map[string]string `json:"databases,omitempty"`
}
type Store struct {
	recall *recallIndex
	network
	sync.Mutex
	file   *os.File
	events []Event
	tasks  map[int]Task
	failed bool
}

func openStore(path string) (*Store, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0600)
	if err != nil {
		return nil, err
	}
	s := &Store{file: f, tasks: make(map[int]Task), events: []Event{}}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
		err = s.replay()
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) replay() error {
	r := bufio.NewReader(s.file)
	for {
		line, err := r.ReadBytes('\n')
		if err == io.EOF && len(line) == 0 {
			return nil
		}
		if err != nil {
			return fmt.Errorf("incomplete journal at event %d: %w", len(s.events)+1, err)
		}
		var e Event
		if err = json.Unmarshal(line, &e); err != nil {
			return err
		}
		if e.ID != len(s.events)+1 || e.At.IsZero() {
			return fmt.Errorf("invalid event %d", e.ID)
		}
		t, err := s.next(e)
		if err != nil {
			return fmt.Errorf("event %d: %w", e.ID, err)
		}
		s.apply(e, t)
	}
}

var conflict = errors.New("task changed or action unavailable, refresh tasks")

func (s *Store) next(e Event) (Task, error) {
	var t Task
	if strings.TrimSpace(e.Actor) == "" || len(e.Actor) > 128 {
		return t, errors.New("actor required (max 128 bytes)")
	}
	if strings.TrimSpace(e.Text) == "" {
		return t, errors.New("text required")
	}
	if handled, err := s.validateMessage(e); handled {
		return t, err
	}
	switch e.Action {
	case "memory", "todo":
		if e.Task != 0 || e.Version != 0 {
			return t, errors.New("unexpected task or version")
		}
		if e.Action == "memory" {
			return t, nil
		}
		t = Task{ID: e.ID, Title: e.Text, Status: "open"}
	case "database", "claim", "note", "release", "done", "reopen":
		var ok bool
		t, ok = s.tasks[e.Task]
		if !ok || t.Version != e.Version {
			return t, conflict
		}
		switch e.Action {
		case "database":
			if !validName.MatchString(e.Text) {
				return t, errors.New("use 1-64 letters, digits, underscores or hyphens")
			}
			if _, ok := t.Databases[e.Text]; ok {
				return t, conflict
			}
			files := make(map[string]string)
			for k, v := range t.Databases {
				files[k] = v
			}
			files[e.Text] = filepath.Join(filepath.Dir(s.file.Name()), fmt.Sprintf("task-%d", t.ID), e.Text+".sqlite")
			t.Databases = files
		case "claim":
			if t.Status != "open" {
				return t, conflict
			}
			t.Status = "active"
			t.Owner = e.Actor
		case "release":
			if t.Status != "active" {
				return t, conflict
			}
			t.Status = "open"
			t.Owner = ""
		case "done":
			if t.Status != "active" || t.Owner != e.Actor {
				return t, conflict
			}
			t.Status = "done"
			t.Owner = ""
		case "reopen":
			if t.Status != "done" {
				return t, conflict
			}
			t.Status = "open"
		}
	default:
		return t, errors.New("unknown action")
	}
	t.Version = e.ID
	t.Updated = e.At
	return t, nil
}

func (s *Store) apply(e Event, t Task) {
	s.events = append(s.events, e)
	s.record(e)
	if t.ID != 0 {
		s.tasks[t.ID] = t
	}
}

var unavailable = errors.New("journal write failed, inspect disk and restart")

func (s *Store) append(c Command) (Event, error) {
	s.Lock()
	defer s.Unlock()
	if s.failed {
		return Event{}, unavailable
	}
	e := Event{len(s.events) + 1, time.Now().UTC(), c}
	t, err := s.next(e)
	if err != nil {
		return Event{}, err
	}
	if c.Action == "database" {
		if err = createDB(t.Databases[c.Text]); err != nil {
			return Event{}, fmt.Errorf("%w: %v", dbFailure, err)
		}
	}
	b, err := json.Marshal(e)
	if err != nil {
		return Event{}, err
	}
	if _, err = s.file.Write(append(b, '\n')); err == nil {
		err = s.file.Sync()
	}
	if err != nil {
		s.failed = true
		return Event{}, fmt.Errorf("%w: %v", unavailable, err)
	}
	s.apply(e, t)
	return e, nil
}

var validName = regexp.MustCompile("^[a-zA-Z0-9_-]{1,64}$")
var dbFailure = errors.New("cannot create database")

func createDB(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	uri := url.URL{Scheme: "file", Path: path}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return err
	}
	defer db.Close()
	// Initialize a valid SQLite header without imposing a schema.
	_, err = db.Exec("VACUUM")
	return err
}
