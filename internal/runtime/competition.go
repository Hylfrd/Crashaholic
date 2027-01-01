package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/settings"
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
		if err := r.P.DB.QueryRow("SELECT EXISTS(SELECT 1 FROM challenges WHERE source=? AND external_id!='')", o.Server).Scan(&bound); err != nil {
			return r.Config, err
		}
		if bound {
			return r.Config, errors.New("已有平台题目，不能切换来源")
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
	if _, err = r.P.DB.Exec("UPDATE options SET server=? WHERE id=1", id); err != nil {
		return r.Config, err
	}
	r.Config.Servers = cfg.Servers
	return r.Config, nil
}

func (r *Runtime) Discover(ctx context.Context) (contest.Discovery, error) {
	o, err := r.Options()
	if err != nil {
		return contest.Discovery{}, err
	}
	if o.Server == "" {
		return contest.Discovery{}, errors.New("select a server first")
	}
	c, err := r.openPlatform(ctx, o.Server)
	if err != nil {
		return contest.Discovery{}, err
	}
	defer c.Close()
	return c.Discover(ctx)
}

// Local delivery is independent of any competition API. Raw MCP calls and
// receipt interpretation happen only in explicit Main turns.
func (r *Runtime) exchange() {
	defer r.wg.Done()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-ticker.C:
		case <-r.network:
		}
		r.mu.Lock()
		paused := r.paused
		r.mu.Unlock()
		if paused {
			continue
		}
		if err := r.deliverLocal(); err != nil {
			r.P.Emit("delivery_error", "", "", err.Error())
		}
	}
}
