package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

type Client struct{ Root string }
type response struct {
	Value json.RawMessage
	Error string
}

func (c Client) dir() string    { return filepath.Join(c.Root, "temp", "service") }
func (c Client) socket() string { return filepath.Join(c.dir(), "control.sock") }

// One request per local connection. Never auto-replay a mutating operation
// after a lost reply; subsequent reads can reconnect to a restarted service.
func (c Client) Call(q Request, dst any) error {
	conn, err := net.DialTimeout("unix", c.socket(), 2*time.Second)
	if err != nil {
		return fmt.Errorf("后台未连接：%w", err)
	}
	defer conn.Close()
	limit := 45 * time.Second
	if q.Action == "ping" || q.Action == "status" {
		limit = 3 * time.Second
	}
	// Path-backed attachment staging may run for hours on a very large file.
	// The request itself still carries only paths and metadata.
	if hasStreamingUpload(q) {
		_ = conn.SetDeadline(time.Time{})
	} else {
		_ = conn.SetDeadline(time.Now().Add(limit))
	}
	if err = json.NewEncoder(conn).Encode(q); err != nil {
		return err
	}
	var reply response
	if err = json.NewDecoder(conn).Decode(&reply); err != nil {
		return fmt.Errorf("后台连接中断，请刷新状态：%w", err)
	}
	if reply.Error != "" {
		return errors.New(reply.Error)
	}
	if dst != nil {
		return json.Unmarshal(reply.Value, dst)
	}
	return nil
}

func (c Client) Ping() (int, error) {
	var pid int
	err := c.Call(Request{Action: "ping"}, &pid)
	return pid, err
}
func (c Client) Online() bool { _, err := c.Ping(); return err == nil }
func missing(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)
}

func (c Client) Ensure(ctx context.Context) error {
	_, err := c.Ping()
	if err == nil {
		return nil
	}
	if !missing(err) {
		return err
	}
	if err = c.spawn(); err != nil {
		return err
	}
	return c.wait(ctx, true)
}
func (c Client) wait(ctx context.Context, running bool) error {
	limit := time.NewTimer(30 * time.Second)
	defer limit.Stop()
	tick := time.NewTicker(120 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-limit.C:
			return fmt.Errorf("等待后台超时，请检查 %s", filepath.Join(c.dir(), "service.log"))
		case <-tick.C:
			if running {
				if c.Online() {
					return nil
				}
			} else if c.stopped() {
				return nil
			}
		}
	}
}

func Manage(ctx context.Context, root, action string, out io.Writer) error {
	c := Client{Root: root}
	switch action {
	case "run":
		return c.serve(ctx)
	case "stop", "restart":
		err := c.Call(Request{Action: "shutdown"}, nil)
		if err != nil && !missing(err) {
			return err
		}
		if err := c.wait(ctx, false); err != nil {
			return err
		}
		if action == "stop" {
			fmt.Fprintln(out, "后台已停止")
			return nil
		}
	case "status":
		var state Status
		if err := c.Call(Request{Action: "status"}, &state); err != nil {
			if missing(err) {
				fmt.Fprintln(out, "后台未运行")
				return nil
			}
			return err
		}
		fmt.Fprintf(out, "后台运行中  PID %d  项目 %d\n", state.PID, len(state.Projects))
		for _, p := range state.Projects {
			fmt.Fprintf(out, "  %s  %s  执行中 %d 轮  排队 %d 条消息\n", p.Name, p.State(), p.Running, p.Queued)
		}
		fmt.Fprintln(out, "停止整个后台：ctfagent service stop（首页 X）；首页 Esc 只退出界面")
		return nil
	case "start":
	default:
		return errors.New("service start | stop | restart | status | run")
	}
	if err := c.Ensure(ctx); err != nil {
		return err
	}
	pid, err := c.Ping()
	if err == nil {
		fmt.Fprintf(out, "后台运行中  PID %d\n", pid)
	}
	return err
}

func (p ProjectState) State() string {
	if p.Error != "" {
		return "不可用"
	}
	if p.Mode == "auto" {
		if p.Auto == nil {
			return "不可用"
		}
		switch p.Auto.Phase {
		case "prepared":
			return "待开始"
		case "running":
			return "运行中"
		case "completed":
			return "已完成"
		case "deadline":
			return "已到时"
		case "stopped":
			return "已停止"
		case "failed":
			return "失败"
		default:
			return p.Auto.Phase
		}
	}
	o := p.Options
	switch {
	case p.Mode == "auto" && !o.InWindow(p.Mode):
		return "未到赛程"
	case o.Paused:
		return "已暂停"
	case p.Running > 0:
		return "运行中"
	case p.Queued > 0:
		return "等待中"
	default:
		return "空闲"
	}
}
