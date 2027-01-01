// Command ctfagent runs the local service or attaches a terminal client.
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
	"syscall"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/service"
	"github.com/Hylfrd/Crashaholic/internal/settings"
	"github.com/Hylfrd/Crashaholic/internal/tui"
	"golang.org/x/term"
)

const usage = "ctfagent [-root DIR] tui | service start|status|stop|restart|run | list | settings | credentials list|set NAME|remove NAME | mcp-import | mcp-check NAME | new manual NAME | new auto NAME | open NAME"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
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
	// A malformed configuration must not prevent inspection or shutdown.
	if len(args) == 2 && args[0] == "service" && (args[1] == "status" || args[1] == "stop") {
		path, err := filepath.Abs(*root)
		if err != nil {
			return err
		}
		return service.Manage(ctx, path, args[1], os.Stdout)
	}
	cfg, err := settings.Load(*root)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		if term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd())) {
			return runTUI(ctx, cfg)
		}
		args = []string{"list"}
	}
	out := json.NewEncoder(os.Stdout)
	switch args[0] {
	case "service":
		if len(args) != 2 {
			return errors.New(usage)
		}
		return service.Manage(ctx, cfg.Root, args[1], os.Stdout)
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
		return runTUI(ctx, cfg)
	case "settings":
		return out.Encode(map[string]any{"directory": filepath.Join(cfg.Root, "config"), "settings": cfg.Limits, "agents": cfg.Agents})
	case "credentials":
		return runCredentials(cfg, args, os.Stdin, os.Stderr, out)
	case "list", "new", "open":
		client := service.Client{Root: cfg.Root}
		if args[0] == "list" && !client.Online() {
			list, e := project.List(cfg.Root)
			if e != nil {
				return e
			}
			return out.Encode(list)
		}
		if (args[0] == "new" && len(args) < 3) || (args[0] == "open" && len(args) < 2) {
			return errors.New(usage)
		}
		if e := client.Ensure(ctx); e != nil {
			return e
		}
		switch args[0] {
		case "list":
			var list []project.Info
			if e := client.Call(service.Request{Action: "list"}, &list); e != nil {
				return e
			}
			return out.Encode(list)
		case "new":
			var created project.Info
			if e := client.Call(service.Request{Action: "create", Mode: args[1], Project: strings.Join(args[2:], " ")}, &created); e != nil {
				return e
			}
			return out.Encode(created)
		}
		return serve(ctx, client, strings.Join(args[1:], " "), os.Stdin, out)
	default:
		return errors.New(usage)
	}
}

func runTUI(ctx context.Context, cfg settings.Config) error {
	client := service.Client{Root: cfg.Root}
	if err := client.Ensure(ctx); err != nil {
		return err
	}
	return tui.Run(ctx, cfg)
}

// Main uses newline-delimited JSON events and replies. Plain lines address Main.
func serve(ctx context.Context, client service.Client, name string, in io.Reader, out *json.Encoder) error {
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
	var opened service.Opened
	if err := client.Call(service.Request{Action: "open", Project: name}, &opened); err != nil {
		return err
	}
	cursor := opened.Cursor
	if err := out.Encode(map[string]any{"opened": opened.Status}); err != nil {
		return err
	}
	call := func(c service.Command, out any) error {
		return client.Call(service.Request{Project: opened.ID, Action: "command", Command: c}, out)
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
			var events []project.Event
			e := call(service.Command{Op: "events", After: cursor}, &events)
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
			c := service.Command{Op: "message"}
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
			for _, paths := range [][]string{c.Files, c.Images} {
				for i, path := range paths {
					abs, e := filepath.Abs(path)
					if e != nil {
						return e
					}
					paths[i] = abs
				}
			}
			var reply json.RawMessage
			err := call(c, &reply)
			var v any = reply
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
