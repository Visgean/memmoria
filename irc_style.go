package main

import (
	"fmt"
	"hash/fnv"
	"slices"
	"sort"
	"strings"
)

func (t *terminal) paint(code, text string) string {
	if !t.color {
		return text
	}
	return "\033[" + code + "m" + text + "\033[0m"
}

func (t *terminal) speaker(name string) string {
	h := fnv.New32a()
	h.Write([]byte(name))
	palette := []string{"1;96", "1;94", "1;92", "1;95", "1;93", "1;91"}
	return t.paint(palette[int(h.Sum32()%uint32(len(palette)))], safeText(name))
}

// Keep the same shortcuts as new rooms appear during a session.
func (t *terminal) loadRooms() error {
	var state struct{ Channels map[string]bool }
	if err := requestJSON(t.h, t.base+"/channels", nil, &state); err != nil {
		return err
	}
	var added []string
	for room := range state.Channels {
		if !slices.Contains(t.rooms, room) {
			added = append(added, room)
		}
	}
	sort.Strings(added)
	t.rooms = append(t.rooms, added...)
	return nil
}

func (t *terminal) label(room string) string {
	index := slices.Index(t.rooms, room)
	if index < 0 {
		return safeText(room)
	}
	colors := []string{"1;36", "1;33", "1;35", "1;32", "1;34", "1;31"}
	return t.paint(colors[index%len(colors)], fmt.Sprintf("%d %s", index+1, safeText(room)))
}
func (t *terminal) listRooms() {
	var parts []string
	for _, room := range t.rooms {
		label := t.label(room)
		if room == t.room {
			label = "[" + label + "]"
		}
		parts = append(parts, label)
	}
	t.print(strings.Join(parts, "   "))
}

func (t *terminal) prompt() string {
	prefix := ""
	if t.all {
		prefix = t.paint("2", "ALL → ")
	}
	return t.speaker(t.actor) + " · " + prefix + t.label(t.room) + " > "
}

func (t *terminal) display(e Event) string {
	tag := t.paint("2", safeText(e.room()))
	if idx := slices.Index(t.rooms, e.room()); idx >= 0 {
		tag = t.paint("2", fmt.Sprintf("%d %s", idx+1, safeText(e.room())))
	}
	if e.Action == "dm" {
		tag = t.paint("95", "DM → "+safeText(e.Target))
	}
	text := safeText(e.Text)
	for _, m := range mentions.FindAllStringSubmatch(text, -1) {
		if strings.TrimRight(m[1], ".") == t.actor {
			text = strings.ReplaceAll(text, "@"+t.actor, t.paint("7", "@"+t.actor))
			break
		}
	}
	meta := t.paint("2", fmt.Sprintf("%s · %d", e.At.Local().Format("15:04"), e.ID))
	return fmt.Sprintf("%s  %s  %s  %s", t.speaker(e.Actor), text, tag, meta)
}

func (t *terminal) switchRoom(room string) error {
	if room == "" {
		return fmt.Errorf("no previous channel")
	}
	if room != t.room {
		if err := t.post("join", room, room); err != nil {
			return err
		}
		t.previous, t.room = t.room, room
		if !slices.Contains(t.rooms, room) {
			t.rooms = append(t.rooms, room)
		}
	}
	t.all = false
	t.listRooms()
	return t.history(room)
}

func (t *terminal) cycle(step int) error {
	if err := t.loadRooms(); err != nil {
		return err
	}
	n := len(t.rooms)
	if n < 2 {
		return fmt.Errorf("only one channel · use /join NAME to create another")
	}
	index := slices.Index(t.rooms, t.room)
	return t.switchRoom(t.rooms[(index+step+n)%n])
}

func (t *terminal) taskList(tasks []Task, filter string) string {
	var lines []string
	for _, status := range []string{"active", "open", "done"} {
		if filter != "" && status != filter {
			continue
		}
		for _, task := range tasks {
			if task.Status != status {
				continue
			}
			owner := t.paint("2", "unassigned")
			badge := t.paint("93", "open  ")
			switch status {
			case "active":
				owner = t.speaker(task.Owner)
				badge = t.paint("92", "active")
			case "done":
				owner = "—"
				badge = t.paint("2", "done  ")
			}
			lines = append(lines, fmt.Sprintf("%s  %s  #%d %s  %s", badge, owner, task.ID, safeText(task.Title), t.paint("2", fmt.Sprintf("v%d", task.Version))))
		}
	}
	if len(lines) == 0 {
		if filter == "" {
			return "No tasks yet"
		}
		return "No " + filter + " tasks"
	}
	return strings.Join(lines, "\n")
}
