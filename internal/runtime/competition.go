package runtime

import (
	"context"
	"errors"
	"fmt"
	"github.com/Autumn-27/artex/internal/contest"
	"github.com/Autumn-27/artex/internal/project"
	"strings"
	"time"
)

type Options struct {
	Server   string `json:"server"`
	Start    int64  `json:"start_ms"`
	End      int64  `json:"end_ms"`
	Writeups bool   `json:"writeups"`
	Paused   bool   `json:"paused"`
}

func (r *Runtime) Options() (Options, error) {
	var o Options
	err := r.P.DB.QueryRow("SELECT server,start_ms,end_ms,writeups,paused FROM options").Scan(&o.Server, &o.Start, &o.End, &o.Writeups, &o.Paused)
	return o, err
}
func (r *Runtime) Configure(server, start, end string, wp *bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	o, e := r.Options()
	if e != nil {
		return e
	}
	if server != "" {
		if r.P.Info.Mode != "auto" {
			return errors.New("manual projects do not connect to MCP")
		}
		if _, ok := r.Config.Servers[server]; !ok {
			return errors.New("unknown config/mcp.toml server")
		}
		if o.Server != server && o.Server != "" {
			cs, err := r.P.Challenges()
			if err != nil {
				return err
			}
			if len(cs) > 0 {
				return errors.New("已有赛题，不能更换比赛来源")
			}
		}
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
	_, e = r.P.DB.Exec("UPDATE options SET server=?,start_ms=?,end_ms=?,writeups=?", o.Server, o.Start, o.End, o.Writeups)
	r.signal()
	return e
}
func (r *Runtime) Schedule(start, end string) error { return r.Configure("", start, end, nil) }
func (r *Runtime) Discover(ctx context.Context) (contest.Discovery, error) {
	o, e := r.Options()
	if e != nil {
		return contest.Discovery{}, e
	}
	if o.Server == "" {
		return contest.Discovery{}, errors.New("select a server first")
	}
	c, e := contest.Open(ctx, r.Config.Servers[o.Server])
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
		if e := r.deliverLocal(); e != nil {
			r.P.Emit("delivery_error", "", "", e.Error())
		}
		if r.P.Info.Mode != "auto" || time.Now().Before(nextCheck) {
			continue
		}
		o, e := r.Options()
		if e != nil || !o.live() {
			continue
		}
		ctx, cancel := context.WithDeadline(r.ctx, minTime(time.Now().Add(45*time.Second), time.UnixMilli(o.End)))
		if client == nil || remote != o.Server {
			if client != nil {
				client.Close()
			}
			remote = o.Server
			client, e = contest.Open(ctx, r.Config.Servers[remote])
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
			var items []contest.Challenge
			items, e = client.Sync(ctx)
			if e == nil {
				for _, v := range items {
					if !r.live(remote) {
						break
					}
					_, _, e = r.Import(project.Input{Source: remote, ExternalID: v.ID, Name: v.Name, Category: v.Category, Description: v.Description, Attachments: v.Attachments, Hints: v.Hints})
					if e != nil {
						break
					}
				}
			}
			nextSync = time.Now().Add(time.Duration(r.Config.Limits.Poll) * time.Second)
		}
		cancel()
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
func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}
func (o Options) live() bool {
	now := time.Now().UnixMilli()
	return !o.Paused && o.Server != "" && o.Start > 0 && now >= o.Start && now < o.End
}
func (r *Runtime) live(server string) bool {
	o, e := r.Options()
	return e == nil && o.Server == server && o.live()
}
func (r *Runtime) submitPending(ctx context.Context, c *contest.Client, d contest.Discovery, o Options, check bool) error {
	flags, e := r.P.Flags()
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
		if accepted[f.ChallengeID] {
			continue
		}
		if f.Status != "FOUND" && !(check && f.Status == "UNKNOWN") {
			continue
		}
		if !r.live(o.Server) {
			return nil
		}
		ch, e := r.P.Challenge(f.ChallengeID)
		if e != nil {
			return e
		}
		if ch.Source != o.Server || ch.ExternalID == "" {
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
				receipt = contest.Receipt{Status: "unknown", Message: "提交结果未知，等待回查"}
			}
		}
		status := strings.ToUpper(receipt.Status)
		if status != "ACCEPTED" && status != "REJECTED" {
			status = "UNKNOWN"
		}
		if e = r.P.SetFlagStatus(f.ID, status, marshal(receipt)); e != nil {
			return fmt.Errorf("record receipt: %w", e)
		}
		if status == "ACCEPTED" {
			accepted[f.ChallengeID] = true
		}
	}
	return nil
}
