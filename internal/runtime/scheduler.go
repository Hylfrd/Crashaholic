package runtime

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Autumn-27/artex/agent"
)

func (r *Runtime) loop() {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	defer r.wg.Done()
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-tick.C:
			if err := r.maintain(); err != nil {
				r.P.Emit("dispatch_error", "", "", err.Error())
			}
			continue
		case <-r.wake:
		}
		if e := r.dispatch(); e != nil {
			r.P.Emit("dispatch_error", "", "", e.Error())
		}
	}
}

type pendingTurn struct {
	preview           *livePreview
	id                int64
	handoff           string
	session, msg, key string
	profile           string
}

func (r *Runtime) dispatch() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	o, err := r.Options()
	if err != nil {
		return err
	}
	r.syncSchedule(o)
	// Defer automatic receipt review while paused, without blocking chat.
	rows, e := r.P.DB.Query(`SELECT t.id,t.session_id,t.message,coalesce(t.request_key,''),coalesce(m.profile,'')
 FROM turns t JOIN (
 SELECT coalesce(min(id) FILTER(WHERE session_id=? AND id>? AND
 (request_key LIKE 'user:%' OR request_key LIKE 'upload:%')),min(id)) id
 FROM turns WHERE status='queued'
 AND (? OR (coalesce(request_key,'') NOT LIKE 'review:%' AND coalesce(request_key,'') NOT LIKE 'watch:%'))
 AND (? OR (id>? AND (request_key LIKE 'user:%' OR request_key LIKE 'upload:%')))
 GROUP BY session_id) q ON q.id=t.id
 LEFT JOIN session_models m ON m.session_id=t.session_id ORDER BY t.id`, r.P.Info.MainID, r.startupCursor, r.windowOpen, !r.managed || r.windowOpen, r.startupCursor)
	if e != nil {
		return e
	}
	var queue []pendingTurn
	for rows.Next() {
		var q pendingTurn
		if e = rows.Scan(&q.id, &q.session, &q.msg, &q.key, &q.profile); e != nil {
			rows.Close()
			return e
		}
		queue = append(queue, q)
	}
	if e = errors.Join(rows.Err(), rows.Close()); e != nil {
		return e
	}
	for _, q := range queue {
		if r.ctx.Err() != nil {
			return nil
		}
		if _, ok := r.active[q.session]; ok {
			continue
		}
		n := len(r.active)
		if _, ok := r.active[r.P.Info.MainID]; ok {
			n--
		}
		if q.session != r.P.Info.MainID && (!r.windowOpen || n >= r.Config.Limits.Parallel) {
			continue
		}
		s, err := r.P.Session(q.session)
		if err == nil && s.ChallengeID != "" {
			state, e := r.control(s.ChallengeID)
			if e != nil {
				return e
			}
			// Once a manual answer is delivered the research jobs are gated,
			// but follow-up messages (including requests from Writeup) still
			// belong to their recipient. Do not resume old work assignments.
			if state.Verdict == "DELIVERED" && (strings.HasPrefix(q.key, "user:") || strings.HasPrefix(q.key, "upload:") || strings.HasPrefix(q.msg, "[会话消息，来源 ")) && s.Role != "writeup" {
				state.Verdict = ""
			}
			if (!o.Writeups && s.Role == "writeup") || !r.available(s, state) {
				continue
			}
		}
		if err == nil && strings.HasPrefix(q.key, "intake:") {
			s, err = r.P.RefreshSource(s.ID)
		}
		if err != nil {
			if _, e := r.P.DB.Exec("UPDATE turns SET status='failed', result=?,finished_ms=? WHERE id=?", err.Error(), time.Now().UnixMilli(), q.id); e != nil {
				return e
			}
			r.P.Emit("session_error", "", q.session, err.Error())
			pulse(r.wake)
			continue
		}
		cfg, err := r.Config.WithSessionModel(s.Role, q.profile).Model(s.Role)
		if err != nil {
			// Preserve the message until configuration is supplied on reopen.
			r.mainEvent("needs_model", s, err.Error())
			continue
		}
		ctx := agent.WithModelObserver(r.ctx, r.tokenObserver(s, cfg))
		if s.ChallengeID != "" {
			if _, err = r.P.DB.Exec("INSERT OR REPLACE INTO turn_versions VALUES(?,?)", q.id, s.Version); err != nil {
				return err
			}
		}
		if _, err = r.P.DB.Exec("UPDATE turns SET status='running', started_ms=? WHERE id=?", time.Now().UnixMilli(), q.id); err != nil {
			return err
		}
		ctx, cancel := context.WithCancelCause(ctx)
		q.preview = &livePreview{id: q.id, started: time.Now().UnixMilli()}
		r.active[s.ID] = runningTurn{session: s, cancel: cancel, profile: q.profile, preview: q.preview, digest: strings.HasPrefix(q.key, "watch:")}
		r.wg.Add(1)
		go r.execute(ctx, s, cfg, q)
	}
	return nil
}
