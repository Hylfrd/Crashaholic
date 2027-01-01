package runtime

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
)

// Context is the most recent provider request (input + output). Total is the
// lifetime sum, including work done before context compaction. The remaining
// counters are the detailed backend baseline used by the project Token summary.
type SessionTokens struct {
	Override, Active              string
	Role                          string
	Total, Context                int64
	Model, Adapter                string
	Window                        int
	Input, Output                 int64
	CacheRead, CacheWrite         int64
	Requests                      int64
	LastInput, LastOutput         int64
	LastCacheRead, LastCacheWrite int64
	LastDurationMS                int64
	LastStatus, LastAt            string
}

type RoleUsage struct {
	Role       string `json:"role"`
	Sessions   int64  `json:"sessions"`
	Requests   int64  `json:"requests"`
	Total      int64  `json:"total"`
	Input      int64  `json:"input"`
	Output     int64  `json:"output"`
	CacheRead  int64  `json:"cache_read"`
	CacheWrite int64  `json:"cache_write"`
	Tools      int64  `json:"tools"`
}

type ToolUsageCount struct {
	Name      string `json:"name"`
	Calls     int64  `json:"calls"`
	Completed int64  `json:"completed"`
	Failed    int64  `json:"failed"`
}

type ToolUsage struct {
	Calls       int64            `json:"calls"`
	Completed   int64            `json:"completed"`
	Failed      int64            `json:"failed"`
	Interrupted int64            `json:"interrupted"`
	Running     int64            `json:"running"`
	Top         []ToolUsageCount `json:"top"`
}

type ProjectUsage struct {
	Sessions   int64       `json:"sessions"`
	Total      int64       `json:"total"`
	Input      int64       `json:"input"`
	Output     int64       `json:"output"`
	CacheRead  int64       `json:"cache_read"`
	CacheWrite int64       `json:"cache_write"`
	Requests   int64       `json:"requests"`
	Roles      []RoleUsage `json:"roles"`
	Tools      ToolUsage   `json:"tools"`
}

type ModelUsageRecord struct {
	Time             string `json:"time"`
	Session          string `json:"session"`
	Role             string `json:"role"`
	Turn             int64  `json:"turn_id,omitempty"`
	Request          int    `json:"request"`
	Model            string `json:"model"`
	Adapter          string `json:"adapter"`
	FlashAdapter     bool   `json:"flash_adapter"`
	InputTokens      int    `json:"input_tokens"`
	OutputTokens     int    `json:"output_tokens"`
	CacheReadTokens  int    `json:"cache_read_tokens"`
	CacheWriteTokens int    `json:"cache_write_tokens"`
	CacheMissTokens  int    `json:"cache_miss_tokens"`
	DurationMS       int64  `json:"duration_ms"`
	Status           string `json:"status"`
}

func initTokenUsage(db *sql.DB) error {
	_, err := db.Exec(`
 CREATE TABLE IF NOT EXISTS session_tokens (
  session_id TEXT PRIMARY KEY REFERENCES sessions(id),
  total INTEGER NOT NULL, last_context INTEGER NOT NULL,
  model TEXT NOT NULL, window_tokens INTEGER NOT NULL,
  adapter TEXT NOT NULL DEFAULT '', input_tokens INTEGER NOT NULL DEFAULT 0,
  output_tokens INTEGER NOT NULL DEFAULT 0, cache_read_tokens INTEGER NOT NULL DEFAULT 0,
  cache_write_tokens INTEGER NOT NULL DEFAULT 0, requests INTEGER NOT NULL DEFAULT 0,
  last_input INTEGER NOT NULL DEFAULT 0, last_output INTEGER NOT NULL DEFAULT 0,
  last_cache_read INTEGER NOT NULL DEFAULT 0, last_cache_write INTEGER NOT NULL DEFAULT 0,
  last_duration_ms INTEGER NOT NULL DEFAULT 0, last_status TEXT NOT NULL DEFAULT '',
  last_at TEXT NOT NULL DEFAULT ''
 );` + modelMetricsSchema)
	return err
}

func modelAdapter(cfg agent.Config) string {
	adapter := cfg.Provider()
	if agent.IsDeepSeekFlash(cfg.Model) {
		adapter += "+deepseek-flash"
	}
	return adapter
}

func nonNegative(v int) int64 {
	if v < 0 {
		return 0
	}
	return int64(v)
}

func (r *Engine) appendModelUsage(record ModelUsageRecord) {
	if r.P == nil {
		return
	}
	b, err := json.Marshal(record)
	if err != nil {
		return
	}
	dir := filepath.Join(r.P.Dir, "logs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return
	}
	r.usageMu.Lock()
	defer r.usageMu.Unlock()
	f, err := os.OpenFile(filepath.Join(dir, "model_usage.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return
	}
	_, _ = f.Write(append(b, '\n'))
	_ = f.Close()
}

func (r *Engine) tokenObserver(s project.Session, cfg agent.Config, turnID int64) *agent.ModelObserver {
	var mu sync.Mutex
	var currentInput, currentOutput, currentCacheRead, currentCacheWrite int64
	var sequence int
	adapter := modelAdapter(cfg)
	metrics := metricWriter{db: r.P.DB, session: s.ID, turn: turnID, window: cfg.CompactionWindow()}
	return &agent.ModelObserver{
		Compacted: func(event agent.CompactionMetrics) {
			if err := metrics.compaction(event); err != nil {
				r.mainEvent("usage_error", s, err.Error())
			}
		},
		Started: func() {
			mu.Lock()
			currentInput, currentOutput, currentCacheRead, currentCacheWrite = 0, 0, 0, 0
			sequence++
			mu.Unlock()
			if s.ChallengeID != "" {
				if _, err := r.P.DB.Exec("INSERT INTO usage(challenge_id,calls) VALUES(?,1) ON CONFLICT(challenge_id) DO UPDATE SET calls=calls+1", s.ChallengeID); err != nil {
					r.mainEvent("usage_error", s, err.Error())
				}
			}
		},
		Usage: func(u llm.Usage) {
			in, out := nonNegative(u.InputTokens), nonNegative(u.OutputTokens)
			read, write := nonNegative(u.CacheReadTokens), nonNegative(u.CacheWriteTokens)
			total := in + out
			if total == 0 && read == 0 && write == 0 {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			currentInput += in
			currentOutput += out
			currentCacheRead += read
			currentCacheWrite += write
			context := currentInput + currentOutput
			_, err := r.P.DB.Exec(`INSERT INTO session_tokens
 (session_id,total,last_context,model,window_tokens,adapter,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens)
 VALUES (?,?,?,?,?,?,?,?,?,?) ON CONFLICT(session_id) DO UPDATE SET
 total=session_tokens.total+excluded.total, last_context=excluded.last_context,
 model=excluded.model, window_tokens=excluded.window_tokens, adapter=excluded.adapter,
 input_tokens=session_tokens.input_tokens+excluded.input_tokens,
 output_tokens=session_tokens.output_tokens+excluded.output_tokens,
 cache_read_tokens=session_tokens.cache_read_tokens+excluded.cache_read_tokens,
 cache_write_tokens=session_tokens.cache_write_tokens+excluded.cache_write_tokens`,
				s.ID, total, context, cfg.Model, cfg.CompactionWindow(), adapter, in, out, read, write)
			if err != nil {
				r.mainEvent("usage_error", s, err.Error())
			}
		},
		Finished: func(result agent.ModelRequestResult) {
			in, out := nonNegative(result.Usage.InputTokens), nonNegative(result.Usage.OutputTokens)
			read, write := nonNegative(result.Usage.CacheReadTokens), nonNegative(result.Usage.CacheWriteTokens)
			now := time.Now().UTC()
			mu.Lock()
			req := sequence
			context := currentInput + currentOutput
			if in+out > 0 {
				context = in + out
			}
			_, err := r.P.DB.Exec(`INSERT INTO session_tokens
 (session_id,total,last_context,model,window_tokens,adapter,requests,last_input,last_output,last_cache_read,last_cache_write,last_duration_ms,last_status,last_at)
 VALUES (?,0,?,?,?,?,1,?,?,?,?,?,?,?) ON CONFLICT(session_id) DO UPDATE SET
 last_context=CASE WHEN excluded.last_context>0 THEN excluded.last_context ELSE session_tokens.last_context END,
 model=excluded.model, window_tokens=excluded.window_tokens, adapter=excluded.adapter,
 requests=session_tokens.requests+1,
 last_input=excluded.last_input, last_output=excluded.last_output,
 last_cache_read=excluded.last_cache_read, last_cache_write=excluded.last_cache_write,
 last_duration_ms=excluded.last_duration_ms, last_status=excluded.last_status, last_at=excluded.last_at`,
				s.ID, context, cfg.Model, cfg.CompactionWindow(), adapter, in, out, read, write,
				max(int64(0), result.Duration.Milliseconds()), result.Status, now.Format(time.RFC3339Nano))
			mu.Unlock()
			if err != nil {
				r.mainEvent("usage_error", s, err.Error())
			}
			miss := in - read
			if miss < 0 {
				miss = 0
			}
			entry := ModelUsageRecord{
				Time: now.Format(time.RFC3339Nano), Session: s.ID, Role: s.Role, Turn: turnID,
				Request: req, Model: cfg.Model, Adapter: adapter, FlashAdapter: agent.IsDeepSeekFlash(cfg.Model),
				InputTokens: int(in), OutputTokens: int(out), CacheReadTokens: int(read),
				CacheWriteTokens: int(write), CacheMissTokens: int(miss),
				DurationMS: result.Duration.Milliseconds(), Status: result.Status,
			}
			if err := metrics.record(entry, result.Details, now); err != nil {
				r.mainEvent("usage_error", s, err.Error())
			}
			r.appendModelUsage(entry)
		},
	}
}

func (r *Engine) TokenUsage() (map[string]SessionTokens, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rows, err := r.P.DB.Query(`SELECT s.id,s.role,coalesce(t.total,0),coalesce(t.last_context,0),
 coalesce(t.model,''),coalesce(t.window_tokens,0),coalesce(m.profile,''),
 coalesce(t.adapter,''),coalesce(t.input_tokens,0),coalesce(t.output_tokens,0),
 coalesce(t.cache_read_tokens,0),coalesce(t.cache_write_tokens,0),coalesce(t.requests,0),
 coalesce(t.last_input,0),coalesce(t.last_output,0),coalesce(t.last_cache_read,0),
 coalesce(t.last_cache_write,0),coalesce(t.last_duration_ms,0),coalesce(t.last_status,''),coalesce(t.last_at,''),
 coalesce(mr.profile,'')
 FROM sessions s LEFT JOIN session_tokens t ON s.id=t.session_id
 LEFT JOIN session_models m ON s.id=m.session_id
 LEFT JOIN session_model_routes mr ON s.id=mr.session_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]SessionTokens{}
	for rows.Next() {
		var id string
		var u SessionTokens
		var routed string
		if err = rows.Scan(&id, &u.Role, &u.Total, &u.Context, &u.Model, &u.Window, &u.Override,
			&u.Adapter, &u.Input, &u.Output, &u.CacheRead, &u.CacheWrite, &u.Requests,
			&u.LastInput, &u.LastOutput, &u.LastCacheRead, &u.LastCacheWrite,
			&u.LastDurationMS, &u.LastStatus, &u.LastAt, &routed); err != nil {
			return nil, err
		}
		u.Active = u.Override
		if routed != "" {
			u.Active = routed
		}
		if running, ok := r.active[id]; ok {
			u.Active = running.profile
		}
		out[id] = u
	}
	return out, rows.Err()
}

// Include Main and sessions no longer attached to a visible challenge.
func SummarizeSessions(usage map[string]SessionTokens) ProjectUsage {
	var out ProjectUsage
	roles := map[string]*RoleUsage{}
	roleFor := func(name string) *RoleUsage {
		if name == "" {
			name = "unknown"
		}
		role := roles[name]
		if role == nil {
			role = &RoleUsage{Role: name}
			roles[name] = role
		}
		return role
	}
	for _, u := range usage {
		out.Sessions++
		out.Total += u.Total
		out.Input += u.Input
		out.Output += u.Output
		out.CacheRead += u.CacheRead
		out.CacheWrite += u.CacheWrite
		out.Requests += u.Requests
		role := roleFor(u.Role)
		role.Sessions++
		role.Total += u.Total
		role.Input += u.Input
		role.Output += u.Output
		role.CacheRead += u.CacheRead
		role.CacheWrite += u.CacheWrite
		role.Requests += u.Requests
	}

	for _, name := range []string{"main", "triage", "command", "solver", "writeup"} {
		if role := roles[name]; role != nil {
			out.Roles = append(out.Roles, *role)
			delete(roles, name)
		}
	}
	var rest []string
	for name := range roles {
		rest = append(rest, name)
	}
	sort.Strings(rest)
	for _, name := range rest {
		out.Roles = append(out.Roles, *roles[name])
	}
	return out
}

func (r *Engine) ProjectSummary(usage map[string]SessionTokens) (ProjectUsage, error) {
	out := SummarizeSessions(usage)
	rows, err := r.P.DB.Query(`SELECT coalesce(s.role,''),count(*),
 coalesce(sum(CASE WHEN a.status='completed' THEN 1 ELSE 0 END),0),
 coalesce(sum(CASE WHEN a.status='failed' THEN 1 ELSE 0 END),0),
 coalesce(sum(CASE WHEN a.status='interrupted' THEN 1 ELSE 0 END),0),
 coalesce(sum(CASE WHEN a.status='running' THEN 1 ELSE 0 END),0)
 FROM tool_activity a JOIN turns t ON t.id=a.turn_id JOIN sessions s ON s.id=t.session_id
 GROUP BY coalesce(s.role,'')`)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var roleName string
		var calls, completed, failed, interrupted, running int64
		if err = rows.Scan(&roleName, &calls, &completed, &failed, &interrupted, &running); err != nil {
			rows.Close()
			return out, err
		}
		for i := range out.Roles {
			if out.Roles[i].Role == roleName {
				out.Roles[i].Tools += calls
				break
			}
		}
		out.Tools.Calls += calls
		out.Tools.Completed += completed
		out.Tools.Failed += failed
		out.Tools.Interrupted += interrupted
		out.Tools.Running += running
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return out, err
	}
	if err = rows.Close(); err != nil {
		return out, err
	}

	rows, err = r.P.DB.Query(`SELECT name,count(*),
 coalesce(sum(CASE WHEN status='completed' THEN 1 ELSE 0 END),0),
 coalesce(sum(CASE WHEN status IN ('failed','interrupted') THEN 1 ELSE 0 END),0)
 FROM tool_activity GROUP BY name ORDER BY count(*) DESC,name ASC LIMIT 8`)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var item ToolUsageCount
		if err = rows.Scan(&item.Name, &item.Calls, &item.Completed, &item.Failed); err != nil {
			rows.Close()
			return out, err
		}
		out.Tools.Top = append(out.Tools.Top, item)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return out, err
	}
	if err = rows.Close(); err != nil {
		return out, err
	}

	return out, nil
}

// A running turn keeps the configuration it was dispatched with.
func (r *Engine) SetSessionModel(id, profile string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, err := r.P.Session(id)
	if err != nil {
		return err
	}
	if profile != "" {
		if m, ok := r.Config.Models[profile]; !ok || m.Name == "" {
			return errors.New("此模型尚未配置")
		}
	}
	if profile == "" {
		_, err = r.P.DB.Exec("DELETE FROM session_models WHERE session_id=?", id)
	} else {
		_, err = r.P.DB.Exec("INSERT INTO session_models(session_id,profile) VALUES(?,?) ON CONFLICT(session_id) DO UPDATE SET profile=excluded.profile", id, profile)
	}
	if err == nil {
		err = r.setSessionModelRoute(s.ID, s.Role, profile)
	}
	if err == nil {
		pulse(r.wake)
	}
	return err
}
