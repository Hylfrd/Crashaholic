package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Autumn-27/artex/internal/contest"
	"github.com/Autumn-27/artex/internal/settings"
)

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
	if r.P.Info.Mode == "auto" && !o.Paused {
		return r.Config, errors.New("请先按 P 暂停项目再导入比赛配置，已填赛程会保留")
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
	if len(r.active) != 0 {
		return r.Config, errors.New("当前有会话在执行，请在本轮结束后导入 MCP 配置")
	}
	current, err := settings.Load(r.Config.Root)
	if err != nil {
		return r.Config, err
	}
	id, err := current.ImportContest(strings.NewReader(document))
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
