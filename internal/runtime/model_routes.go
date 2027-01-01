package runtime

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
)

const (
	modelFailureThreshold      = 5
	defaultModelHealthInterval = 10 * time.Minute
)

const modelRouteSchema = `
CREATE TABLE IF NOT EXISTS model_routes(
 role TEXT PRIMARY KEY,
 active_index INTEGER NOT NULL DEFAULT 0,
 generation INTEGER NOT NULL DEFAULT 0,
 next_health_ms INTEGER NOT NULL DEFAULT 0,
 updated_ms INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS session_model_routes(
 session_id TEXT PRIMARY KEY REFERENCES sessions(id),
 role TEXT NOT NULL,
 profile TEXT NOT NULL,
 mode TEXT NOT NULL DEFAULT 'role',
 preferred TEXT NOT NULL DEFAULT '',
 consecutive INTEGER NOT NULL DEFAULT 0,
 updated_ms INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS model_route_meta(
 key TEXT PRIMARY KEY,
 value TEXT NOT NULL
);`

var routedRoles = []string{"main", "triage", "command", "solver", "writeup"}

// ModelSwitch describes a Role whose new Sessions currently use a backup.
type ModelSwitch struct {
	Role      string `json:"role"`
	Profile   string `json:"profile"`
	Index     int    `json:"index"`
	UpdatedMS int64  `json:"updated_ms"`
}

func routesRole(role string) bool {
	for _, candidate := range routedRoles {
		if role == candidate {
			return true
		}
	}
	return false
}

func (r *Engine) routeChain(role string) []string {
	return r.Config.Agents[role].RouteModels()
}

func (r *Engine) modelHealthInterval() time.Duration {
	if r != nil && r.healthInterval > 0 {
		return r.healthInterval
	}
	return defaultModelHealthInterval
}

func (r *Engine) initializeModelRoutes() error {
	r.routeMu.Lock()
	defer r.routeMu.Unlock()
	now := time.Now().UnixMilli()
	tx, err := r.P.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, role := range routedRoles {
		if _, err = tx.Exec("INSERT OR IGNORE INTO model_routes(role,updated_ms) VALUES(?,?)", role, now); err != nil {
			return err
		}
		if err = r.clampModelRoute(tx, role); err != nil {
			return err
		}
	}
	var initialized string
	err = tx.QueryRow("SELECT value FROM model_route_meta WHERE key='sessions_initialized'").Scan(&initialized)
	if errors.Is(err, sql.ErrNoRows) {
		// The first build with routing pins every pre-existing Session to the
		// Role's current route. Sessions created later bind when first used.
		rows, queryErr := tx.Query(`SELECT s.id,s.role,coalesce(m.profile,'') FROM sessions s
		 LEFT JOIN session_models m ON m.session_id=s.id
		 WHERE s.role IN ('main','triage','command','solver','writeup')`)
		if queryErr != nil {
			return queryErr
		}
		type existingSession struct {
			id, role, override string
		}
		var sessions []existingSession
		for rows.Next() {
			var s existingSession
			if err = rows.Scan(&s.id, &s.role, &s.override); err != nil {
				rows.Close()
				return err
			}
			sessions = append(sessions, s)
		}
		if err = errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		for _, s := range sessions {
			profile := s.override
			mode := "role"
			if profile != "" {
				mode = "override"
			} else {
				var active int
				if err = tx.QueryRow("SELECT active_index FROM model_routes WHERE role=?", s.role).Scan(&active); err != nil {
					return err
				}
				chain := r.routeChain(s.role)
				if len(chain) > 0 {
					active = max(0, min(active, len(chain)-1))
					profile = chain[active]
				}
			}
			if _, err = tx.Exec(`INSERT OR IGNORE INTO session_model_routes
			 (session_id,role,profile,mode,preferred,updated_ms) VALUES(?,?,?,?,?,?)`,
				s.id, s.role, profile, mode, s.override, now); err != nil {
				return err
			}
		}
		if _, err = tx.Exec("INSERT INTO model_route_meta(key,value) VALUES('sessions_initialized','1')"); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	return tx.Commit()
}

func (r *Engine) clampModelRoute(tx *sql.Tx, role string) error {
	chain := r.routeChain(role)
	if len(chain) == 0 {
		_, err := tx.Exec("UPDATE model_routes SET active_index=0,next_health_ms=0 WHERE role=?", role)
		return err
	}
	var active int
	if err := tx.QueryRow("SELECT active_index FROM model_routes WHERE role=?", role).Scan(&active); err != nil {
		return err
	}
	if active < 0 || active >= len(chain) {
		active = max(0, min(active, len(chain)-1))
		_, err := tx.Exec("UPDATE model_routes SET active_index=?,next_health_ms=?,updated_ms=? WHERE role=?",
			active, time.Now().Add(r.modelHealthInterval()).UnixMilli(), time.Now().UnixMilli(), role)
		return err
	}
	if active == 0 {
		_, err := tx.Exec("UPDATE model_routes SET next_health_ms=0 WHERE role=?", role)
		return err
	}
	return nil
}

func (r *Engine) currentRoleProfileTx(tx *sql.Tx, role string) (int, string, error) {
	var active int
	if err := tx.QueryRow("SELECT active_index FROM model_routes WHERE role=?", role).Scan(&active); err != nil {
		return 0, "", err
	}
	chain := r.routeChain(role)
	if len(chain) == 0 {
		return 0, "", fmt.Errorf("角色 %s 没有可用模型", role)
	}
	active = max(0, min(active, len(chain)-1))
	return active, chain[active], nil
}

// modelAssignment resolves the model fixed to this Session. Other Sessions'
// failures change the Role default for future Sessions, not this binding.
func (r *Engine) modelAssignment(s project.Session, override string) (agent.Config, string, error) {
	if !routesRole(s.Role) {
		cfg, err := r.Config.WithSessionModel(s.Role, override).Model(s.Role)
		return cfg, override, err
	}
	r.routeMu.Lock()
	defer r.routeMu.Unlock()
	tx, err := r.P.DB.Begin()
	if err != nil {
		return agent.Config{}, "", err
	}
	defer tx.Rollback()
	now := time.Now().UnixMilli()
	_, defaultProfile, err := r.currentRoleProfileTx(tx, s.Role)
	if err != nil {
		return agent.Config{}, "", err
	}
	var profile, mode, preferred string
	err = tx.QueryRow(`SELECT profile,mode,preferred FROM session_model_routes WHERE session_id=?`, s.ID).
		Scan(&profile, &mode, &preferred)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		profile, mode, preferred = defaultProfile, "role", ""
		if override != "" {
			profile, mode, preferred = override, "override", override
		}
		if _, err = tx.Exec(`INSERT INTO session_model_routes
		 (session_id,role,profile,mode,preferred,updated_ms) VALUES(?,?,?,?,?,?)`,
			s.ID, s.Role, profile, mode, preferred, now); err != nil {
			return agent.Config{}, "", err
		}
	case err != nil:
		return agent.Config{}, "", err
	case mode == "override" && override != preferred:
		if override == "" {
			profile, mode, preferred = defaultProfile, "role", ""
		} else {
			profile, mode, preferred = override, "override", override
		}
		if _, err = tx.Exec(`UPDATE session_model_routes SET profile=?,mode=?,preferred=?,consecutive=0,updated_ms=?
		 WHERE session_id=?`, profile, mode, preferred, now, s.ID); err != nil {
			return agent.Config{}, "", err
		}
	case mode == "role" && override != "":
		profile, mode, preferred = override, "override", override
		if _, err = tx.Exec(`UPDATE session_model_routes SET profile=?,mode=?,preferred=?,consecutive=0,updated_ms=?
		 WHERE session_id=?`, profile, mode, preferred, now, s.ID); err != nil {
			return agent.Config{}, "", err
		}
	}
	available := false
	if model, ok := r.Config.Models[profile]; ok && model.Name != "" {
		available = mode == "override" || slices.Contains(r.routeChain(s.Role), profile)
	}
	if !available {
		profile = defaultProfile
		mode, preferred = "role", ""
		if _, err = tx.Exec(`UPDATE session_model_routes SET profile=?,mode=?,preferred=?,consecutive=0,updated_ms=?
		 WHERE session_id=?`, profile, mode, preferred, now, s.ID); err != nil {
			return agent.Config{}, "", err
		}
	}
	if err = tx.Commit(); err != nil {
		return agent.Config{}, "", err
	}
	cfg, err := r.Config.ModelWithProfile(s.Role, profile)
	return cfg, profile, err
}

// recordModelResult updates the Session's consecutive upstream-failure count.
// Successful model calls reset it. Cancellation and local tool failures do not.
func (r *Engine) recordModelResult(s project.Session, profile string, result agent.ModelRequestResult) (bool, error) {
	if !routesRole(s.Role) {
		return false, nil
	}
	if result.Status == "completed" {
		r.routeMu.Lock()
		_, err := r.P.DB.Exec(`UPDATE session_model_routes SET consecutive=0,updated_ms=?
		 WHERE session_id=? AND profile=? AND consecutive<>0`, time.Now().UnixMilli(), s.ID, profile)
		r.routeMu.Unlock()
		return false, err
	}
	if !result.UpstreamFailure {
		return false, nil
	}

	r.routeMu.Lock()
	tx, err := r.P.DB.Begin()
	if err != nil {
		r.routeMu.Unlock()
		return false, err
	}
	defer tx.Rollback()
	now := time.Now()
	var role, current, mode string
	var consecutive int
	err = tx.QueryRow(`SELECT role,profile,mode,consecutive FROM session_model_routes WHERE session_id=?`, s.ID).
		Scan(&role, &current, &mode, &consecutive)
	if errors.Is(err, sql.ErrNoRows) {
		tx.Rollback()
		r.routeMu.Unlock()
		return false, nil
	}
	if err != nil {
		tx.Rollback()
		r.routeMu.Unlock()
		return false, err
	}
	// An explicit Session override is owned by the user, and a stale callback
	// from an old assignment must not affect the new route.
	if role != s.Role || current != profile || mode != "role" {
		tx.Rollback()
		r.routeMu.Unlock()
		return false, nil
	}
	consecutive++
	if consecutive < modelFailureThreshold {
		_, err = tx.Exec("UPDATE session_model_routes SET consecutive=?,updated_ms=? WHERE session_id=?",
			consecutive, now.UnixMilli(), s.ID)
		if err == nil {
			err = tx.Commit()
		}
		r.routeMu.Unlock()
		return false, err
	}

	chain := r.routeChain(role)
	active, _, routeErr := r.currentRoleProfileTx(tx, role)
	if routeErr != nil {
		tx.Rollback()
		r.routeMu.Unlock()
		return false, routeErr
	}
	currentIndex := -1
	for i, candidate := range chain {
		if candidate == current {
			currentIndex = i
			break
		}
	}
	target := active
	if currentIndex >= 0 {
		target = max(active, currentIndex+1)
	} else if active == 0 && len(chain) > 1 {
		target = 1
	}
	if target >= len(chain) || target <= currentIndex {
		_, err = tx.Exec("UPDATE session_model_routes SET consecutive=?,updated_ms=? WHERE session_id=?",
			modelFailureThreshold, now.UnixMilli(), s.ID)
		if err == nil {
			err = tx.Commit()
		}
		r.routeMu.Unlock()
		return false, err
	}
	_, err = tx.Exec(`UPDATE session_model_routes SET profile=?,consecutive=0,updated_ms=? WHERE session_id=?`,
		chain[target], now.UnixMilli(), s.ID)
	if err == nil && target > active {
		_, err = tx.Exec(`UPDATE model_routes SET active_index=?,generation=generation+1,next_health_ms=?,updated_ms=? WHERE role=?`,
			target, now.Add(r.modelHealthInterval()).UnixMilli(), now.UnixMilli(), role)
	}
	if err == nil {
		err = tx.Commit()
	}
	tx.Rollback()
	r.routeMu.Unlock()
	if err == nil {
		r.updateRunningProfile(s.ID, chain[target])
		_ = r.P.Emit("model_route_switch", "", s.ID, marshal(map[string]any{
			"role": role, "from": current, "profile": chain[target], "index": target,
		}))
	}
	return err == nil, err
}

func (r *Engine) updateRunningProfile(sessionID, profile string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if running, ok := r.active[sessionID]; ok {
		running.profile = profile
		r.active[sessionID] = running
	}
}

func (r *Engine) modelHealthLoop() {
	defer r.wg.Done()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-r.ctx.Done():
			return
		case now := <-ticker.C:
			if err := r.processModelHealth(r.ctx, now); err != nil && r.ctx.Err() == nil {
				r.P.Emit("model_health_error", "", "", "模型健康检查失败")
			}
		}
	}
}

type modelHealthWork struct {
	role       string
	active     int
	candidates []string
}

func (r *Engine) processModelHealth(ctx context.Context, now time.Time) error {
	r.routeMu.Lock()
	due, err := r.claimDueModelHealth(now)
	r.routeMu.Unlock()
	if err != nil || len(due) == 0 {
		return err
	}
	cache := map[string]error{}
	for _, work := range due {
		for index, profile := range work.candidates {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			probeErr, checked := cache[profile]
			if !checked {
				cfg, err := r.Config.ModelWithProfile(work.role, profile)
				if err != nil {
					probeErr = err
				} else if r.modelProbe != nil {
					probeErr = r.modelProbe(ctx, cfg)
				} else {
					probeErr = agent.CheckModelHealth(ctx, cfg)
				}
				cache[profile] = probeErr
			}
			if probeErr != nil {
				continue
			}
			if err := r.restoreModelRoute(work.role, index, profile, now); err != nil {
				return err
			}
			break
		}
	}
	return nil
}

func (r *Engine) claimDueModelHealth(now time.Time) ([]modelHealthWork, error) {
	rows, err := r.P.DB.Query(`SELECT role,active_index,next_health_ms FROM model_routes
	 WHERE active_index>0 AND next_health_ms>0 AND next_health_ms<=? ORDER BY role`, now.UnixMilli())
	if err != nil {
		return nil, err
	}
	var work []modelHealthWork
	for rows.Next() {
		var item modelHealthWork
		var due int64
		if err := rows.Scan(&item.role, &item.active, &due); err != nil {
			rows.Close()
			return nil, err
		}
		chain := r.routeChain(item.role)
		if len(chain) <= 1 {
			continue
		}
		item.active = max(0, min(item.active, len(chain)-1))
		if item.active == 0 {
			continue
		}
		item.candidates = append([]string(nil), chain[:item.active]...)
		work = append(work, item)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	next := now.Add(r.modelHealthInterval()).UnixMilli()
	for _, item := range work {
		if _, err := r.P.DB.Exec("UPDATE model_routes SET next_health_ms=? WHERE role=? AND active_index=?",
			next, item.role, item.active); err != nil {
			return nil, err
		}
	}
	return work, nil
}

func (r *Engine) restoreModelRoute(role string, target int, profile string, now time.Time) error {
	r.routeMu.Lock()
	tx, err := r.P.DB.Begin()
	if err != nil {
		r.routeMu.Unlock()
		return err
	}
	var active int
	if err = tx.QueryRow("SELECT active_index FROM model_routes WHERE role=?", role).Scan(&active); err != nil {
		tx.Rollback()
		r.routeMu.Unlock()
		return err
	}
	if target >= active {
		tx.Rollback()
		r.routeMu.Unlock()
		return nil
	}
	if _, err = tx.Exec(`UPDATE model_routes SET active_index=?,generation=generation+1,
	 next_health_ms=CASE WHEN ?=0 THEN 0 ELSE ? END,updated_ms=? WHERE role=?`,
		target, target, now.Add(r.modelHealthInterval()).UnixMilli(), now.UnixMilli(), role); err != nil {
		tx.Rollback()
		r.routeMu.Unlock()
		return err
	}
	chain := r.routeChain(role)
	if target+1 < len(chain) {
		args := []any{profile, now.UnixMilli(), role}
		marks := make([]string, 0, len(chain)-target-1)
		for _, lowerPriority := range chain[target+1:] {
			marks = append(marks, "?")
			args = append(args, lowerPriority)
		}
		query := `UPDATE session_model_routes SET profile=?,consecutive=0,updated_ms=?
		 WHERE role=? AND mode='role' AND profile IN (` + strings.Join(marks, ",") + `)`
		if _, err = tx.Exec(query, args...); err != nil {
			tx.Rollback()
			r.routeMu.Unlock()
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		r.routeMu.Unlock()
		return err
	}
	r.routeMu.Unlock()
	return r.P.Emit("model_route_recovered", "", "", marshal(map[string]any{
		"role": role, "profile": profile, "index": target,
	}))
}

func (r *Engine) ActiveModelSwitches() ([]ModelSwitch, error) {
	r.routeMu.Lock()
	defer r.routeMu.Unlock()
	rows, err := r.P.DB.Query(`SELECT role,active_index,updated_ms FROM model_routes
	 WHERE active_index>0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byRole := map[string]ModelSwitch{}
	for rows.Next() {
		var item ModelSwitch
		if err := rows.Scan(&item.Role, &item.Index, &item.UpdatedMS); err != nil {
			return nil, err
		}
		chain := r.routeChain(item.Role)
		if item.Index <= 0 || item.Index >= len(chain) {
			continue
		}
		item.Profile = chain[item.Index]
		byRole[item.Role] = item
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]ModelSwitch, 0, len(byRole))
	for _, role := range routedRoles {
		if item, ok := byRole[role]; ok {
			out = append(out, item)
		}
	}
	return out, nil
}

func (r *Engine) setSessionModelRoute(sessionID, role, override string) error {
	if !routesRole(role) {
		return nil
	}
	r.routeMu.Lock()
	defer r.routeMu.Unlock()
	tx, err := r.P.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UnixMilli()
	if override != "" {
		if _, err = tx.Exec(`INSERT INTO session_model_routes
		 (session_id,role,profile,mode,preferred,consecutive,updated_ms) VALUES(?,?,?,?,?,0,?)
		 ON CONFLICT(session_id) DO UPDATE SET role=excluded.role,profile=excluded.profile,
		 mode=excluded.mode,preferred=excluded.preferred,consecutive=0,updated_ms=excluded.updated_ms`,
			sessionID, role, override, "override", override, now); err != nil {
			return err
		}
	} else {
		_, profile, err := r.currentRoleProfileTx(tx, role)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(`INSERT INTO session_model_routes
		 (session_id,role,profile,mode,preferred,consecutive,updated_ms) VALUES(?,?,?,?,?,0,?)
		 ON CONFLICT(session_id) DO UPDATE SET role=excluded.role,profile=excluded.profile,
		 mode=excluded.mode,preferred='',consecutive=0,updated_ms=excluded.updated_ms`,
			sessionID, role, profile, "role", "", now); err != nil {
			return err
		}
	}
	return tx.Commit()
}
