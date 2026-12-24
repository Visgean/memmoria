package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/user"
	"strings"
)

func identity() string {
	if name := os.Getenv("MEMMORIA_ACTOR"); name != "" {
		return name
	}
	if os.Getenv("CLAUDECODE") != "" || os.Getenv("CLAUDE_CODE_SESSION_ID") != "" {
		return "claude"
	}
	if os.Getenv("CODEX_THREAD_ID") != "" || os.Getenv("CODEX_SESSION_ID") != "" || os.Getenv("CODEX_CI") != "" {
		return "codex"
	}
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return os.Getenv("USER")
}

type agentTransport struct{ actor string }

func (t agentTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("X-Memmoria-Actor", t.actor)
	for _, key := range []string{"MEMMORIA_SESSION", "CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID", "CODEX_SESSION_ID"} {
		if id := os.Getenv(key); id != "" {
			sum := sha256.Sum256([]byte(id))
			r.Header.Set("X-Memmoria-Session", fmt.Sprintf("%x", sum[:6]))
			break
		}
	}
	return http.DefaultTransport.RoundTrip(r)
}

func roomName(raw string) (string, error) {
	if raw == "." || raw == ".." || strings.Contains(raw, "/") {
		return resolveFolder(raw)
	}
	room := "#" + strings.TrimPrefix(raw, "#")
	if !validRoom(room) {
		return "", errors.New("invalid channel name")
	}
	return room, nil
}

func requestJSON(h *http.Client, endpoint string, c *Command, out any) error {
	var res *http.Response
	var err error
	if c != nil {
		b, _ := json.Marshal(c)
		res, err = h.Post(endpoint, "application/json", bytes.NewReader(b))
	} else {
		res, err = h.Get(endpoint)
	}
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		body, _ := io.ReadAll(res.Body)
		return fmt.Errorf("%s %s", res.Status, body)
	}
	if out == nil {
		_, err = io.Copy(os.Stdout, res.Body)
		return err
	}
	return json.NewDecoder(res.Body).Decode(out)
}

func messaging(h *http.Client, base, actor string, args []string) (bool, error) {
	action := args[0]
	c := Command{Action: action, Actor: actor}
	bad := errors.New(usage)
	switch action {
	case "irc":
		if len(args) > 2 {
			return true, bad
		}
		return true, interactive(h, base, actor, args[1:])
	case "whoami":
		fmt.Println(actor)
		return true, nil
	case "who", "channels":
		if len(args) != 1 {
			return true, bad
		}
		return true, requestJSON(h, base+"/"+action, nil, nil)
	case "register":
		if len(args) != 1 {
			return true, bad
		}
		c.Text = actor
	case "join", "leave":
		if len(args) != 2 {
			return true, bad
		}
		room, err := roomName(args[1])
		if err != nil {
			return true, err
		}
		c.Target = room
		c.Text = room
	case "dm":
		if len(args) < 2 || !nick.MatchString(args[1]) {
			return true, bad
		}
		if len(args) == 2 {
			return true, requestJSON(h, base+"/events?dm="+url.QueryEscape(args[1]), nil, nil)
		}
		if len(args) != 3 {
			return true, bad
		}
		c.Target = args[1]
		c.Text = args[2]
	case "say", "history":
		var raw, room string
		var err error
		switch {
		case action == "say" && len(args) == 4 && args[1] == "-c":
			raw = args[2]
		case action == "history" && len(args) == 2:
			raw = args[1]
		case action == "history" && len(args) == 1, action == "say" && len(args) == 2:
		default:
			return true, bad
		}
		if raw != "" {
			room, err = roomName(raw)
		} else {
			var state struct{ Active string }
			if err = requestJSON(h, base+"/channels", nil, &state); err != nil {
				return true, err
			}
			room = state.Active
			if room == "" {
				room, err = chatFolder()
			}
		}
		if err != nil {
			return true, err
		}
		if action == "history" {
			return true, requestJSON(h, base+"/events?channel="+url.QueryEscape(room), nil, nil)
		}
		c.Action = "chat"
		c.Text = args[len(args)-1]
		if strings.HasPrefix(room, "#") {
			c.Target = room
		} else {
			c.Folder = room
		}
	case "ack":
		if len(args) != 2 {
			return true, bad
		}
		c.Text = args[1]
	case "unread", "watch", "wait":
		if len(args) != 1 {
			return true, bad
		}
		if action == "unread" {
			return true, requestJSON(h, base+"/inbox?after=0", nil, nil)
		}
		cursor := 0
		for {
			var batch []Event
			if err := requestJSON(h, fmt.Sprintf("%s/inbox?after=%d&wait=1", base, cursor), nil, &batch); err != nil {
				return true, err
			}
			for _, e := range batch {
				if err := json.NewEncoder(os.Stdout).Encode(e); err != nil {
					return true, err
				}
				if action == "wait" {
					return true, nil
				}
				cursor = e.ID
			}
		}
	default:
		return false, nil
	}
	return true, requestJSON(h, base+"/events", &c, nil)
}
