package service

import (
	"context"
	"errors"
	"fmt"
	"github.com/Autumn-27/artex/internal/project"
	rt "github.com/Autumn-27/artex/internal/runtime"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Command struct {
	Op          string   `json:"op"`
	Name        string   `json:"name"`
	Description *string  `json:"description"`
	Category    string   `json:"category"`
	ExternalID  string   `json:"external_id"`
	Challenge   string   `json:"challenge"`
	Session     string   `json:"session"`
	Message     string   `json:"message"`
	Files       []string `json:"files"`
	Images      []string `json:"images"`
	Hints       []string `json:"hints"`
	Role        string   `json:"role"`
	Start       string   `json:"start"`
	End         string   `json:"end"`
	Server      string   `json:"server"`
	Writeups    *bool    `json:"writeups"`
	Flag        string   `json:"flag_id"`
	Status      string   `json:"status"`
	After       int64    `json:"after"`
}

func (c Command) importInput(p *project.Project) (project.Input, error) {
	in := project.Input{Name: c.Name, Source: "manual", ExternalID: c.ExternalID}
	if p.Info.Mode != "manual" {
		return in, errors.New("自动项目由 MCP 同步材料")
	}
	if c.Challenge != "" {
		var err error
		in, err = p.Input(c.Challenge)
		if err != nil {
			return in, err
		}
		if c.Name != "" {
			in.Name = c.Name
		}
	}
	if c.Category != "" {
		in.Category = c.Category
	}
	if c.Description != nil {
		in.Description = *c.Description
	}
	in.Hints = append(in.Hints, c.Hints...)
	if in.Attachments == nil {
		in.Attachments = map[string][]byte{}
	}
	if in.Images == nil {
		in.Images = map[string][]byte{}
	}
	var size int64
	for i, files := range [][]string{c.Files, c.Images} {
		target := in.Attachments
		if i == 1 {
			target = in.Images
		}
		seen := map[string]bool{}
		for _, name := range files {
			base := filepath.Base(name)
			if seen[strings.ToLower(base)] {
				return in, errors.New("duplicate file name: " + base)
			}
			seen[strings.ToLower(base)] = true
			st, err := os.Lstat(name)
			if err != nil {
				return in, err
			}
			size += st.Size()
			if !st.Mode().IsRegular() || size > 128<<20 {
				return in, errors.New("expected regular files totalling at most 128 MiB")
			}
			target[base], err = os.ReadFile(name)
			if err != nil {
				return in, err
			}
		}
	}
	return in, nil
}
func handle(ctx context.Context, r *rt.Runtime, c Command) (any, error) {
	switch c.Op {
	case "status":
		return r.Status()
	case "events":
		return r.P.Events(c.After)
	case "inbox":
		return r.Inbox(c.After)
	case "sessions":
		return r.P.Sessions(c.Challenge)
	case "import":
		in, err := c.importInput(r.P)
		if err != nil {
			return nil, err
		}
		v, changed, err := r.Import(in)
		return map[string]any{"challenge": v, "changed": changed}, err
	case "message":
		return r.SendFiles(c.Session, c.Message, nil)
	case "delegate":
		return r.Delegate(c.Session, c.Role, c.Message)
	case "stop":
		return true, r.Stop(c.Session)
	case "refresh":
		return r.Refresh(c.Session)
	case "pause", "resume":
		if c.Challenge != "" {
			return true, r.ControlChallenge(c.Challenge, c.Op, c.Message)
		}
		return true, r.PauseFromUI(c.Op == "pause")
	case "cancel":
		return true, r.ControlChallenge(c.Challenge, "cancel", c.Message)
	case "configure":
		return true, r.Configure(c.Server, c.Start, c.End, c.Writeups)
	case "discover":
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		return r.Discover(ctx)
	case "confirm":
		status := strings.ToUpper(c.Status)
		if r.P.Info.Mode != "manual" || status != "ACCEPTED" && status != "REJECTED" {
			return nil, errors.New("manual verdict must be accepted or rejected")
		}
		return true, r.P.SetFlagStatus(c.Flag, status, "user")
	case "history":
		id := c.Session
		if id == "" || id == "main" {
			id = r.P.Info.MainID
		}
		rows, err := r.P.DB.QueryContext(ctx, "SELECT id,message,status,result FROM turns WHERE session_id=? AND id>? ORDER BY id LIMIT 100", id, c.After)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		history := []map[string]any{}
		for rows.Next() {
			var turn int64
			var msg, result, state string
			if err = rows.Scan(&turn, &msg, &state, &result); err != nil {
				return nil, err
			}
			history = append(history, map[string]any{"turn": turn, "message": msg, "result": result, "status": state})
		}
		return history, rows.Err()
	default:
		return nil, fmt.Errorf("unknown operation %q", c.Op)
	}
}
