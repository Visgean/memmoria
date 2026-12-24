package main

import (
	"errors"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// All network state is protected by Store's mutex. Replay rebuilds subscriptions
// in order, so joining a room doesn't retroactively deliver its entire history.
type network struct {
	agents  map[string]*agent
	rooms   map[string]bool
	changed chan struct{}
}
type agent struct {
	Seen     time.Time `json:"last_seen"`
	Online   bool      `json:"online"`
	Activity string    `json:"activity"`
	Session  string    `json:"session,omitempty"`
	joined   map[string]bool
	active   string
	pending  []int
	direct   int // latest unacknowledged DM or explicit mention
}

func (n *network) get(name string) *agent {
	if n.agents == nil {
		n.agents = map[string]*agent{}
		n.rooms = map[string]bool{"#general": true}
	}
	if n.agents[name] == nil {
		n.agents[name] = &agent{joined: map[string]bool{}}
	}
	return n.agents[name]
}

var nick = regexp.MustCompile("^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$")
var mentions = regexp.MustCompile(`(?:^|[^A-Za-z0-9_.@-])@([A-Za-z0-9_][A-Za-z0-9_.-]*)`)

func validRoom(room string) bool {
	return strings.HasPrefix(room, "#") && nick.MatchString(room[1:]) || filepath.IsAbs(room) && filepath.Clean(room) == room && !strings.ContainsRune(room, 0)
}

func (s *Store) validateMessage(e Event) (bool, error) {
	bad := errors.New("invalid message target or arguments")
	if e.Action == "chat" && e.Target == "" && filepath.IsAbs(e.Folder) && validRoom(e.Folder) && e.Task == 0 && e.Version == 0 {
		return true, nil
	}
	if e.Folder != "" {
		return true, bad
	}
	switch e.Action {
	case "chat":
		if !strings.HasPrefix(e.Target, "#") || !validRoom(e.Target) {
			return true, bad
		}
	case "join", "leave":
		if !validRoom(e.Target) {
			return true, bad
		}
	case "dm":
		if !nick.MatchString(e.Target) {
			return true, bad
		}
	case "ack":
		id, err := strconv.Atoi(e.Text)
		if err != nil || id < 1 || id > len(s.events) || e.Target != "" {
			return true, bad
		}
	case "register":
		if e.Target != "" {
			return true, bad
		}
	default:
		if e.Target != "" {
			return true, bad
		}
		return false, nil
	}
	if !nick.MatchString(e.Actor) || e.Task != 0 || e.Version != 0 {
		return true, bad
	}
	return true, nil
}

func (e Event) room() string {
	if e.Folder != "" {
		return e.Folder
	}
	return e.Target
}
func (n *network) record(e Event) {
	a := n.get(e.Actor)
	a.Seen = e.At
	a.Activity = e.Action
	switch e.Action {
	case "join":
		n.rooms[e.Target] = true
		a.joined[e.Target] = true
		a.active = e.Target
	case "leave":
		delete(a.joined, e.Target)
		if a.active == e.Target {
			a.active = ""
		}
	case "ack":
		id, _ := strconv.Atoi(e.Text)
		if a.direct <= id {
			a.direct = 0
		}
		for len(a.pending) > 0 && a.pending[0] <= id {
			a.pending = a.pending[1:]
		}
	case "dm":
		if e.Target != e.Actor {
			recipient := n.get(e.Target)
			recipient.direct = e.ID
			recipient.pending = append(recipient.pending, e.ID)
		}
	case "chat":
		room := e.room()
		n.rooms[room] = true
		a.joined[room] = true
		addressed := map[string]bool{}
		for _, m := range mentions.FindAllStringSubmatch(e.Text, -1) {
			name := strings.TrimRight(m[1], ".")
			n.get(name)
			addressed[name] = true
		}
		for name, other := range n.agents {
			if name != e.Actor && (other.joined[room] || addressed[name]) {
				if addressed[name] {
					other.direct = e.ID
				}
				other.pending = append(other.pending, e.ID)
			}
		}
	}
	if n.changed != nil {
		close(n.changed)
		n.changed = nil
	}
}

func (s *Store) presence(r *http.Request) {
	name := r.Header.Get("X-Memmoria-Actor")
	if !nick.MatchString(name) {
		return
	}
	s.Lock()
	defer s.Unlock()
	a := s.get(name)
	a.Seen = time.Now().UTC()
	a.Session = r.Header.Get("X-Memmoria-Session")
	a.Activity = r.URL.Path
}
func (s *Store) networkRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /who", func(w http.ResponseWriter, r *http.Request) {
		s.Lock()
		out := map[string]agent{}
		for name, a := range s.agents {
			if a.Seen.IsZero() {
				continue
			}
			copy := *a
			copy.Online = time.Since(a.Seen) < 90*time.Second
			out[name] = copy
		}
		s.Unlock()
		respond(w, out)
	})
	mux.HandleFunc("GET /channels", func(w http.ResponseWriter, r *http.Request) {
		s.Lock()
		a := s.get(r.Header.Get("X-Memmoria-Actor"))
		rooms := map[string]bool{}
		for room := range s.rooms {
			rooms[room] = a.joined[room]
		}
		active := a.active
		s.Unlock()
		respond(w, map[string]any{"active": active, "channels": rooms})
	})
	mux.HandleFunc("GET /inbox", s.inbox)
	mux.HandleFunc("GET /signals", func(w http.ResponseWriter, r *http.Request) {
		name := r.Header.Get("X-Memmoria-Actor")
		if !notifyName(name) {
			http.Error(w, "invalid notification name", 400)
			return
		}
		s.Lock()
		latest := s.get(name).direct
		s.Unlock()
		respond(w, signal{Latest: latest, Directory: filepath.Dir(s.file.Name())})
	})
}

func (s *Store) inbox(w http.ResponseWriter, r *http.Request) {
	name := r.Header.Get("X-Memmoria-Actor")
	after, err := strconv.Atoi(r.URL.Query().Get("after"))
	if !nick.MatchString(name) || err != nil || after < 0 {
		http.Error(w, "invalid actor or cursor", 400)
		return
	}
	timeout := time.NewTimer(20 * time.Second)
	defer timeout.Stop()
	for {
		s.Lock()
		messages := []Event{}
		for _, id := range s.get(name).pending {
			if id > after {
				messages = append(messages, s.events[id-1])
			}
		}
		if s.changed == nil {
			s.changed = make(chan struct{})
		}
		changed := s.changed
		s.Unlock()
		if len(messages) > 0 || r.URL.Query().Get("wait") != "1" {
			respond(w, messages)
			return
		}
		select {
		case <-changed:
		case <-r.Context().Done():
			return
		case <-timeout.C:
			respond(w, messages)
			return
		}
	}
}
