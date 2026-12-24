package main

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/chzyer/readline"
)

const chatHelp = `Type a message and press Enter to send it to the prompt's channel.
  Tab / Ctrl-G              cycle forward / backward
  /1 /2 …   /-              switch by number or return to the last channel
  /join NAME or /join .     change destination and show recent messages
  /all   /focus             follow every channel or only the current one
  /channels   /who          list channels or agent activity
  /recall TEXT              search shared memory, chat and tasks
  /tasks [open|active|done] list shared tasks, optionally by status
  /dm NAME TEXT             send a direct message
  /unread   /ack ID         review inbox or acknowledge through an event
  /help   /quit             show commands or exit`

func safeText(s string) string {
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, s)
}

type terminal struct {
	rooms             []string
	previous          string
	color             bool
	h                 *http.Client
	base, actor, room string
	all               bool
	line              *readline.Instance
	after             int
}

func (t *terminal) print(s string) { fmt.Fprintln(t.line.Stdout(), s) }
func (t *terminal) post(action, target, text string) error {
	c := Command{Actor: t.actor, Action: action, Target: target, Text: text}
	if action == "chat" && strings.HasPrefix(target, "/") {
		c.Folder = target
		c.Target = ""
	}
	var event Event
	return requestJSON(t.h, t.base+"/events", &c, &event)
}
func (t *terminal) history(room string) error {
	var events []Event
	if err := requestJSON(t.h, t.base+"/events?channel="+url.QueryEscape(room), nil, &events); err != nil {
		return err
	}
	for _, e := range events[max(0, len(events)-20):] {
		t.print(t.display(e))
	}
	return nil
}
func (t *terminal) refresh(initial bool) error {
	var events []Event
	if err := requestJSON(t.h, fmt.Sprintf("%s/events?live=1&after=%d", t.base, t.after), nil, &events); err != nil {
		return err
	}
	for _, e := range events {
		if e.Action == "chat" && !slices.Contains(t.rooms, e.room()) {
			t.rooms = append(t.rooms, e.room())
		}
	}
	if initial && len(events) > 30 {
		events = events[len(events)-30:]
	}
	for _, e := range events {
		if t.all || e.room() == t.room || e.Action == "dm" {
			t.print(t.display(e))
		}
		t.after = e.ID
	}
	return nil
}
func (t *terminal) handle(input string) error {
	cmd, arg, _ := strings.Cut(input, " ")
	arg = strings.TrimSpace(arg)
	switch cmd {
	case "/help":
		t.print(chatHelp)
	case "/all":
		t.all = true
		t.print("Following all channels")
	case "/focus":
		t.all = false
		t.print("Following " + safeText(t.room))
	case "/next":
		return t.cycle(1)
	case "/prev":
		return t.cycle(-1)
	case "/back", "/-":
		return t.switchRoom(t.previous)
	case "/join", "/j":
		room, err := roomName(arg)
		if err != nil {
			return err
		}
		return t.switchRoom(room)
	case "/dm":
		name, msg, _ := strings.Cut(arg, " ")
		return t.post("dm", name, strings.TrimSpace(msg))
	case "/ack":
		return t.post("ack", "", arg)
	case "/unread":
		var messages []Event
		if err := requestJSON(t.h, t.base+"/inbox?after=0", nil, &messages); err != nil {
			return err
		}
		if len(messages) == 0 {
			t.print("Inbox empty")
		}
		for _, e := range messages {
			t.print(t.display(e))
		}
	case "/recall":
		if arg == "" {
			return fmt.Errorf("usage: /recall TEXT")
		}
		var results searchResult
		h := *t.h
		h.Timeout = time.Minute
		if err := requestJSON(&h, t.base+"/recall?q="+url.QueryEscape(arg), nil, &results); err != nil {
			return err
		}
		t.print(fmt.Sprintf("Recall · %s · %d results", results.Mode, len(results.Matches)))
		for _, hit := range results.Matches {
			where := hit.Channel
			if hit.Task != 0 {
				where = fmt.Sprintf("task #%d", hit.Task)
			}
			t.print(fmt.Sprintf("%s  %s  %s", t.speaker(hit.Actor), safeText(hit.Text), t.paint("2", fmt.Sprintf("%s %s · event %d", hit.Kind, safeText(where), hit.ID))))
		}
	case "/tasks":
		if arg != "" && arg != "open" && arg != "active" && arg != "done" {
			return fmt.Errorf("usage: /tasks [open|active|done]")
		}
		var tasks []Task
		if err := requestJSON(t.h, t.base+"/tasks", nil, &tasks); err != nil {
			return err
		}
		t.print(t.taskList(tasks, arg))
	case "/who":
		var agents map[string]agent
		if err := requestJSON(t.h, t.base+"/who", nil, &agents); err != nil {
			return err
		}
		var lines []string
		for name, a := range agents {
			status := t.paint("2", "idle  ")
			if a.Online {
				status = t.paint("92", "online")
			}
			lines = append(lines, fmt.Sprintf("%s %s %s  %s", t.speaker(name)+strings.Repeat(" ", max(0, 20-len(name))), status, a.Seen.Local().Format("Jan 02 15:04"), safeText(a.Activity)))
		}
		sort.Strings(lines)
		t.print(strings.Join(lines, "\n"))
	case "/channels", "/ls":
		if err := t.loadRooms(); err != nil {
			return err
		}
		t.listRooms()
	default:
		if num, err := strconv.Atoi(strings.TrimPrefix(input, "/")); strings.HasPrefix(input, "/") && err == nil {
			if num < 1 || num > len(t.rooms) {
				return fmt.Errorf("unknown channel number · use /ls")
			}
			return t.switchRoom(t.rooms[num-1])
		}
		if strings.HasPrefix(input, "/") {
			t.print("Unknown command. Use /help.")
			return nil
		}
		return t.post("chat", t.room, input)
	}
	return nil
}

func interactive(h *http.Client, base, actor string, args []string) error {
	t := terminal{h: h, base: base, actor: actor, room: "#general", all: len(args) == 0}
	var err error
	if len(args) > 0 {
		t.room, err = roomName(args[0])
		if err != nil {
			return err
		}
	}
	if err = t.post("join", t.room, t.room); err != nil {
		return err
	}
	t.rooms = []string{"#general"}
	if err = t.loadRooms(); err != nil {
		return err
	}
	t.color = os.Getenv("MEMMORIA_COLOR") == "always" || readline.IsTerminal(int(os.Stdout.Fd())) && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
	keys := make(chan int)
	switched := make(chan struct{})
	stop := make(chan struct{})
	cfg := &readline.Config{DisableAutoSaveHistory: true}
	if readline.DefaultIsTerminal() {
		// Returning false queues an extra read in readline v1.5.1 and can block Close.
		// Finish a channel switch with the cursor at the end of the draft.
		cfg.FuncFilterInputRune = func(r rune) (rune, bool) {
			if r != '\t' && r != 7 {
				return r, true
			}
			step := 1
			if r == 7 {
				step = -1
			}
			select {
			case keys <- step:
			case <-stop:
				return readline.CharLineEnd, true
			}
			select {
			case <-switched:
			case <-stop:
			}
			return readline.CharLineEnd, true
		}
	}
	line, err := readline.NewEx(cfg)
	if err != nil {
		return err
	}
	defer line.Close()
	defer close(stop)
	t.line = line
	mode := "current channel"
	if t.all {
		mode = "all channels"
	}
	t.print("Memmoria · " + t.speaker(actor) + " · following " + mode + " · /help")
	if err = t.refresh(true); err != nil {
		return err
	}
	t.listRooms()
	t.print("Tab next · Ctrl-G previous · /2 switch · /- back · /ls channels")
	inputs := make(chan string)
	prompt := func() {
		line.SetPrompt(t.prompt())
		go func() {
			input, err := line.Readline()
			if err != nil {
				input = "/quit"
			}
			select {
			case inputs <- strings.TrimSpace(input):
			case <-stop:
			}
		}()
	}
	prompt()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	offline := false
	for {
		select {
		case step := <-keys:
			if err = t.cycle(step); err != nil {
				t.print(safeText(err.Error()))
			}
			line.SetPrompt(t.prompt())
			line.Refresh()
			switched <- struct{}{}
		case input := <-inputs:
			if input == "/quit" || input == "/q" {
				return nil
			}
			if input != "" {
				if err = t.handle(input); err != nil {
					t.print(safeText(err.Error()))
				}
			}
			if err = t.refresh(false); err != nil {
				t.print(safeText(err.Error()))
			}
			prompt()
		case <-tick.C:
			err = t.refresh(false)
			if err != nil && !offline {
				t.print("Disconnected. Retrying…")
			}
			if err == nil && offline {
				t.print("Reconnected")
			}
			offline = err != nil
		}
	}
}
