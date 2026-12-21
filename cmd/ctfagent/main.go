// Command ctfagent owns a local project. There is no network listener.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/Autumn-27/artex/internal/project"
	rt "github.com/Autumn-27/artex/internal/runtime"
	"github.com/Autumn-27/artex/internal/settings"
	"github.com/Autumn-27/artex/internal/tui"
	"golang.org/x/term"
)

const usage = "ctfagent [-root DIR] tui | list | settings | mcp-import | mcp-check NAME | new manual NAME | new auto NAME | open NAME"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if e := start(ctx); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
func start(ctx context.Context) error {
	exe, e := os.Executable()
	if e != nil {
		return e
	}
	dir := filepath.Dir(exe)
	if _, err := os.Stat("go.mod"); err == nil {
		if _, err := os.Stat("cmd/ctfagent/main.go"); err == nil {
			dir = "runtime"
		}
	}
	root := flag.String("root", dir, "local configuration and projects")
	flag.Usage = func() { fmt.Fprintln(os.Stderr, usage) }
	flag.Parse()
	args := flag.Args()
	cfg, err := settings.Load(*root)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		if term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd())) {
			return tui.Run(ctx, cfg)
		}
		args = []string{"list"}
	}
	out := json.NewEncoder(os.Stdout)
	switch args[0] {
	case "mcp-import":
		name, err := cfg.ImportContest(os.Stdin)
		if err != nil {
			return err
		}
		return out.Encode(map[string]string{"registered": name})
	case "mcp-check":
		if len(args) != 2 {
			return errors.New(usage)
		}
		client, err := cfg.OpenContest(ctx, args[1])
		if err != nil {
			return err
		}
		defer client.Close()
		result, err := client.Check(ctx)
		if err != nil {
			return err
		}
		return out.Encode(result)
	case "tui":
		return tui.Run(ctx, cfg)
	case "settings":
		return out.Encode(map[string]any{"directory": filepath.Join(cfg.Root, "config"), "settings": cfg.Limits, "agents": cfg.Agents})
	case "list":
		list, err := project.List(cfg.Root)
		if err != nil {
			return err
		}
		return out.Encode(list)
	case "new":
		if len(args) < 3 {
			return errors.New(usage)
		}
		p, err := project.Create(cfg.Root, strings.Join(args[2:], " "), args[1])
		if err != nil {
			return err
		}
		defer p.Close()
		return out.Encode(p.Info)
	case "open":
		if len(args) < 2 {
			return errors.New(usage)
		}
		p, err := project.Open(cfg.Root, strings.Join(args[1:], " "))
		if err != nil {
			return err
		}
		defer p.Close()
		r, err := rt.Open(ctx, p, cfg, nil)
		if err != nil {
			return err
		}
		defer r.Close()
		return serve(ctx, r, os.Stdin, out)
	default:
		return errors.New(usage)
	}
}

type command struct {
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

func (c command) importInput(p *project.Project) (project.Input, error) {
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
func handle(ctx context.Context, r *rt.Runtime, c command) (any, error) {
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
		return true, r.Pause(c.Op == "pause")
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

// Main uses newline-delimited JSON events and replies. Plain lines address Main.
func serve(ctx context.Context, r *rt.Runtime, in io.Reader, out *json.Encoder) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	lines := make(chan string)
	failure := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(in)
		sc.Buffer(make([]byte, 4096), 2<<20)
		for sc.Scan() {
			select {
			case lines <- sc.Text():
			case <-ctx.Done():
				return
			}
		}
		failure <- sc.Err()
	}()
	var cursor int64
	if err := r.P.DB.QueryRow("SELECT coalesce(max(id),0) FROM events").Scan(&cursor); err != nil {
		return err
	}
	status, err := r.Status()
	if err != nil {
		return err
	}
	if err := out.Encode(map[string]any{"opened": status}); err != nil {
		return err
	}
	tick := time.NewTicker(150 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case e := <-failure:
			return e
		case <-tick.C:
			events, e := r.P.Events(cursor)
			if e != nil {
				return e
			}
			for _, ev := range events {
				if e := out.Encode(map[string]any{"event": ev}); e != nil {
					return e
				}
				cursor = ev.ID
			}
		case line := <-lines:
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			c := command{Op: "message"}
			if strings.HasPrefix(line, "{") {
				d := json.NewDecoder(strings.NewReader(line))
				d.DisallowUnknownFields()
				if e := d.Decode(&c); e != nil || d.Decode(&struct{}{}) != io.EOF {
					out.Encode(map[string]string{"error": "invalid command JSON"})
					continue
				}
			} else {
				c.Message = line
			}
			if c.Op == "close" {
				return nil
			}
			v, err := handle(ctx, r, c)
			if err != nil {
				v = map[string]string{"error": err.Error()}
			} else {
				v = map[string]any{"ok": v}
			}
			if e := out.Encode(v); e != nil {
				return e
			}
		}
	}
}
