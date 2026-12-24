package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"time"
)

var openCodeID = regexp.MustCompile("^ses_[a-zA-Z0-9_-]+$")

// Use the CLI to discover and authenticate to the user's local OpenCode service.
func openCodeAPI(result any, args ...string) error {
	bin, err := exec.LookPath("opencode")
	if err != nil {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		bin = filepath.Join(home, ".opencode", "bin", "opencode")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, append([]string{"api"}, args...)...)
	data, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("opencode api %s: %w", args[0], err)
	}
	return json.Unmarshal(data, result)
}

type openCodeSession struct{ ID string }

func resolveOpenCode(id string) (string, error) {
	if id == "" {
		dir, err := os.Getwd()
		if err != nil {
			return "", err
		}
		var list struct{ Data []openCodeSession }
		if err = openCodeAPI(&list, "session.list", "--param", "directory="+dir, "--param", "archived=false", "--param", "limit=2"); err != nil {
			return "", err
		}
		if len(list.Data) != 1 {
			return "", errors.New("expected one OpenCode session here. Choose an ID with opencode session list and run memmoria notify opencode SESSION_ID")
		}
		id = list.Data[0].ID
	}
	if !openCodeID.MatchString(id) {
		return "", errors.New("invalid OpenCode session ID")
	}
	var found struct{ Data openCodeSession }
	if err := openCodeAPI(&found, "session.get", "--param", "sessionID="+id); err != nil {
		return "", err
	}
	if found.Data.ID != id {
		return "", errors.New("OpenCode session lookup mismatch")
	}
	return id, nil
}

func queueOpenCode(r route, message string) error {
	if !openCodeID.MatchString(r.Thread) {
		return errors.New("invalid OpenCode session ID")
	}
	payload, err := json.Marshal(map[string]any{"text": message, "delivery": "queue", "resume": r.Resume})
	if err != nil {
		return err
	}
	var receipt struct {
		Data struct{ SessionID, ID string }
	}
	if err = openCodeAPI(&receipt, "session.prompt", "--param", "sessionID="+r.Thread, "--data", string(payload)); err != nil {
		return err
	}
	if receipt.Data.SessionID != r.Thread || receipt.Data.ID == "" {
		return errors.New("OpenCode did not confirm delivery")
	}
	return nil
}
