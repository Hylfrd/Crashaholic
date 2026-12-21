package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/contest"
	"github.com/Autumn-27/artex/internal/settings"
)

type Options struct {
	Zone     string `json:"timezone"`
	Server   string `json:"server"`
	Start    int64  `json:"start_ms"`
	End      int64  `json:"end_ms"`
	Writeups bool   `json:"writeups"`
	Paused   bool   `json:"paused"`
}

func (r *Runtime) Options() (Options, error) {
	var o Options
	err := r.P.DB.QueryRow("SELECT server,start_ms,end_ms,writeups,paused,zone FROM options").Scan(&o.Server, &o.Start, &o.End, &o.Writeups, &o.Paused, &o.Zone)
	return o, err
}
func (r *Runtime) Configure(server, start, end string, wp *bool) error {
	o, e := r.Options()
	if e != nil {
		return e
	}
	before := o
	if server != "" {
		o.Server = server
	}
	if wp != nil {
		o.Writeups = *wp
	}
	if start != "" || end != "" {
		a, e := time.Parse(time.RFC3339, start)
		if e != nil {
			return e
		}
		b, e := time.Parse(time.RFC3339, end)
		if e != nil {
			return e
		}
		if !b.After(a) {
			return errors.New("end must be after start")
		}
		o.Start, o.End = a.UnixMilli(), b.UnixMilli()
	}
	return r.SaveOptions(before, o)
}

// SaveOptions never silently resumes a paused project, or overwrites a
// concurrent schedule change from another client while the user is editing.
func (r *Runtime) SaveOptions(before, after Options) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	current, err := r.Options()
	if err != nil {
		return err
	}
	if current != before {
		return errors.New("项目设置已变更，请重新打开设置")
	}
	if after.Zone == "" {
		after.Zone = "Asia/Shanghai"
	}
	if _, err = time.LoadLocation(after.Zone); err != nil {
		return errors.New("时区无效")
	}
	if r.P.Info.Mode == "manual" && (after.Start != before.Start || after.End != before.End) && !after.Unscheduled() {
		return errors.New("手动项目由用户启停，不设赛程")
	}
	if (after.Start != 0 || after.End != 0) && (after.Start <= 0 || after.End <= after.Start) {
		return errors.New("请填写完整赛程，结束时间须晚于开始时间")
	}
	if after.Server != "" {
		if _, ok := r.Config.Servers[after.Server]; !ok {
			return errors.New("请选择有效的 MCP 服务")
		}
	}
	if r.P.Info.Mode == "auto" && after.Server != before.Server && before.Server != "" {
		cs, err := r.P.Challenges()
		if err != nil {
			return err
		}
		for _, c := range cs {
			if c.ExternalID != "" && c.Source == before.Server {
				return errors.New("已有平台赛题，不能更换比赛来源")
			}
		}
	}
	if r.P.Info.Mode == "manual" && before.Server != after.Server {
		var bound bool
		if err := r.P.DB.QueryRow("SELECT EXISTS(SELECT 1 FROM platform_targets)").Scan(&bound); err != nil {
			return err
		}
		if bound {
			return errors.New("已有平台题号关联，不能切换提交服务")
		}
	}
	after.Paused = current.Paused
	// Changing a schedule or its source requires the user to arm it again.
	if r.P.Info.Mode == "auto" && (after.Start != before.Start || after.End != before.End || after.Server != before.Server) {
		after.Paused = true
	}
	_, err = r.P.DB.Exec("UPDATE options SET discovery=CASE WHEN server=? THEN discovery ELSE '' END,server=?,start_ms=?,end_ms=?,writeups=?,zone=?,paused=? WHERE id=1", after.Server, after.Server, after.Start, after.End, after.Writeups, after.Zone, after.Paused)
	if err != nil {
		return err
	}
	r.paused = after.Paused
	r.syncSchedule(after)
	r.signal()
	return nil
}

func (o Options) InWindow(mode string) bool {
	if o.Paused {
		return false
	}
	if mode == "manual" {
		return true
	}
	now := time.Now().UnixMilli()
	return o.Server != "" && o.Start > 0 && now >= o.Start && now < o.End
}

func (o Options) Unscheduled() bool { return o.Start == 0 && o.End == 0 }

// Caller holds mu. Preserve interrupted work so rescheduling remains reversible.
func (r *Runtime) syncSchedule(o Options) {
	ready := o.InWindow(r.P.Info.Mode)
	if !ready && r.exchangeCancel != nil {
		r.exchangeCancel()
	}
	if ready != r.windowOpen {
		r.windowOpen = ready
		if !ready {
			r.stopJobs("", "")
		}
		r.signal()
	}
	for _, v := range r.active {
		if v.session.Role != "main" && (!ready || v.session.Role == "writeup" && !o.Writeups) {
			v.cancel(agent.AbortPausedByUser)
		}
	}
}
func (r *Runtime) Schedule(start, end string) error { return r.Configure("", start, end, nil) }

func (r *Runtime) openContest(ctx context.Context, id string) (*contest.Client, error) {
	r.mu.Lock()
	cfg := r.Config
	r.mu.Unlock()
	return cfg.OpenContest(ctx, id)
}

// Project configuration is local input. It must never become a model turn.
func (r *Runtime) ImportContestJSON(document string) (settings.Config, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	o, err := r.Options()
	if err != nil {
		return r.Config, err
	}
	if r.P.Info.Mode == "auto" && (!o.Paused || !o.Unscheduled()) {
		return r.Config, errors.New("请在已暂停且没有赛程的自动项目里导入比赛配置")
	}
	var input struct{ MCPServers map[string]json.RawMessage }
	if json.Unmarshal([]byte(document), &input) != nil || len(input.MCPServers) != 1 {
		return r.Config, errors.New("请单独粘贴一份完整的 mcpServers JSON")
	}
	if r.P.Info.Mode == "auto" && o.Server != "" && input.MCPServers[o.Server] == nil {
		return r.Config, errors.New("请先在项目设置中取消现有服务绑定")
	}
	if r.P.Info.Mode == "manual" && o.Server != "" && input.MCPServers[o.Server] == nil {
		var bound bool
		if err := r.P.DB.QueryRow("SELECT EXISTS(SELECT 1 FROM platform_targets)").Scan(&bound); err != nil {
			return r.Config, err
		}
		if bound {
			return r.Config, errors.New("已有平台题号关联，不能切换提交服务")
		}
	}
	id, err := r.Config.ImportContest(strings.NewReader(document))
	if err != nil {
		return r.Config, err
	}
	cfg, err := settings.Load(r.Config.Root)
	if err != nil {
		return r.Config, err
	}
	if _, err = r.P.DB.Exec("UPDATE options SET server=?,discovery='' WHERE id=1", id); err != nil {
		return r.Config, err
	}
	r.Config.Servers = cfg.Servers
	return r.Config, nil
}
func (r *Runtime) Discover(ctx context.Context) (contest.Discovery, error) {
	o, e := r.Options()
	if e != nil {
		return contest.Discovery{}, e
	}
	if o.Server == "" {
		return contest.Discovery{}, errors.New("select a server first")
	}
	c, e := r.openContest(ctx, o.Server)
	if e != nil {
		return contest.Discovery{}, e
	}
	defer c.Close()
	return r.discover(ctx, c)
}
func (r *Runtime) discover(ctx context.Context, c *contest.Client) (contest.Discovery, error) {
	d, err := c.Discover(ctx)
	if err == nil {
		_, err = r.P.DB.Exec("UPDATE options SET discovery=?", marshal(d.Mapping))
	}
	return d, err
}
func (r *Runtime) exchange() {
	defer r.wg.Done()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var nextSync, nextCheck time.Time
	r.syncErrors = make(map[string]string)
	var client *contest.Client
	var remote string
	var d contest.Discovery
	defer func() {
		if client != nil {
			client.Close()
		}
	}()
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-tick.C:
		case <-r.network:
			nextCheck = time.Time{}
		}
		if r.ctx.Err() != nil {
			return
		}
		r.mu.Lock()
		paused := r.paused
		r.mu.Unlock()
		if paused {
			if client != nil {
				client.Close()
				client = nil
			}
			continue
		}
		if e := r.deliverLocal(); e != nil {
			r.P.Emit("delivery_error", "", "", e.Error())
		}
		if time.Now().Before(nextCheck) {
			continue
		}
		r.mu.Lock()
		o, e := r.Options()
		var hasItems bool
		if e == nil && o.connectedWindow(r.P.Info.Mode) {
			if r.P.Info.Mode == "manual" {
				e = r.P.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM platform_targets p JOIN flags f ON p.challenge_id=f.challenge_id
 WHERE p.server=? AND (f.status='UNKNOWN' OR (f.status='DELIVERED' AND f.id IN (SELECT id FROM current_flags))))`, o.Server).Scan(&hasItems)
			} else {
				e = r.P.DB.QueryRow("SELECT EXISTS(SELECT 1 FROM challenges WHERE source=? AND external_id!='')", o.Server).Scan(&hasItems)
			}
		}
		if e != nil || !o.connectedWindow(r.P.Info.Mode) || !hasItems {
			r.mu.Unlock()
			if client != nil {
				client.Close()
				client = nil
			}
			continue
		}
		deadline := time.Now().Add(45 * time.Second)
		if r.P.Info.Mode == "auto" && o.End > 0 && o.End < deadline.UnixMilli() {
			deadline = time.UnixMilli(o.End)
		}
		ctx, cancel := context.WithDeadline(r.ctx, deadline)
		r.exchangeCancel = cancel
		r.mu.Unlock()
		if client == nil || remote != o.Server {
			if client != nil {
				client.Close()
			}
			remote = o.Server
			client, e = r.openContest(ctx, remote)
			if e == nil {
				d, e = r.discover(ctx, client)
			}
			nextSync = time.Time{}
		}
		due := !time.Now().Before(nextSync)
		if e == nil {
			e = r.submitPending(ctx, client, d, o, due)
		}
		if e == nil && due {
			if r.P.Info.Mode == "auto" {
				e = r.refreshSelected(ctx, client, remote)
			}
			nextSync = time.Now().Add(time.Duration(r.Config.Limits.Poll) * time.Second)
		}
		r.mu.Lock()
		r.exchangeCancel = nil
		r.mu.Unlock()
		stopped := errors.Is(ctx.Err(), context.Canceled)
		cancel()
		if stopped {
			if client != nil {
				client.Close()
				client = nil
			}
			continue
		}
		if e != nil {
			if client != nil {
				client.Close()
				client = nil
			}
			r.P.Emit("mcp_error", "", r.P.Info.MainID, e.Error())
			nextCheck = time.Now().Add(time.Duration(r.Config.Limits.Poll) * time.Second)
		} else {
			nextCheck = nextSync
		}
	}
}
func (o Options) connectedWindow(mode string) bool {
	return o.Server != "" && o.InWindow(mode)
}
func (r *Runtime) live(server string) bool {
	o, e := r.Options()
	return e == nil && o.Server == server && o.connectedWindow(r.P.Info.Mode)
}

func (r *Runtime) submitPending(ctx context.Context, c *contest.Client, d contest.Discovery, o Options, check bool) error {
	flags, e := r.P.DeliveryFlags()
	if e != nil {
		return e
	}
	accepted := map[string]bool{}
	for _, f := range flags {
		if f.Status == "ACCEPTED" {
			accepted[f.ChallengeID] = true
		}
	}
	for _, f := range flags {
		if accepted[f.ChallengeID] && f.Status != "UNKNOWN" {
			continue
		}
		ready := f.Status == "FOUND" && r.P.Info.Mode == "auto" || f.Status == "DELIVERED" && r.P.Info.Mode == "manual"
		if !ready && !(check && f.Status == "UNKNOWN") {
			continue
		}
		if !r.live(o.Server) {
			return nil
		}
		state, e := r.control(f.ChallengeID)
		if e != nil {
			return e
		}
		if state.Paused || (state.Reason != "" && f.Status != "UNKNOWN") {
			continue
		}
		ch, e := r.P.Challenge(f.ChallengeID)
		if e != nil {
			return e
		}
		if r.P.Info.Mode == "manual" {
			if e = r.P.DB.QueryRow("SELECT coalesce((SELECT external_id FROM platform_targets WHERE challenge_id=? AND server=?),'')", ch.ID, o.Server).Scan(&ch.ExternalID); e != nil {
				return e
			}
		} else if ch.Source != o.Server {
			continue
		}
		if ch.ExternalID == "" {
			continue
		}
		var receipt contest.Receipt
		if f.Status == "UNKNOWN" {
			if _, ok := d.Mapping["lookup"]; !ok {
				continue
			}
			receipt, e = c.Lookup(ctx, ch.ExternalID, f.ID)
			if e != nil || receipt.Status == "unknown" {
				continue
			}
		} else {
			if _, ok := d.Mapping["submit"]; !ok {
				r.P.Emit("mapping_required", f.ChallengeID, f.SessionID, "submit")
				continue
			}
			if e = r.P.SetFlagStatus(f.ID, "SUBMITTING", ""); e != nil {
				return e
			}
			receipt, e = c.Submit(ctx, ch.ExternalID, f.Value, f.ID)
			if e != nil {
				receipt = contest.Receipt{Status: "unknown", Unresolved: "提交后未取得有效回执，未重复提交"}
			}
		}
		status := strings.ToUpper(receipt.Status)
		if status != "ACCEPTED" && status != "REJECTED" {
			status = "UNKNOWN"
		}
		if e = r.P.SetFlagStatus(f.ID, status, marshal(receipt)); e != nil {
			return fmt.Errorf("record receipt: %w", e)
		}
		if status == "REJECTED" || status == "ACCEPTED" {
			pulse(r.network)
		}
		if status == "ACCEPTED" {
			accepted[f.ChallengeID] = true
		}
	}
	return nil
}
