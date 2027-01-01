package runtime

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Hylfrd/Crashaholic/agent"
)

func (r *Engine) loop() {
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
	resuming          bool
	id                int64
	session, msg, key string
	profile           string
}

func (r *Engine) dispatch() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	o, err := r.Options()
	if err != nil {
		return err
	}
	r.syncSchedule(o)
	if r.hold {
		return nil
	}
	// A session runs one turn at a time. Explicit priority outranks older
	// low-priority notices; an interrupted turn that is being resumed keeps
	// precedence so a pause/resume cannot replay a different request first.
	rows, e := r.P.DB.Query(`SELECT t.id,t.session_id,t.message,t.request_key,t.profile,t.resuming
 FROM (
  SELECT t.id,t.session_id,t.message,coalesce(t.request_key,'') AS request_key,
   t.started_ms IS NOT NULL AS resuming,t.priority,
   row_number() OVER (
    PARTITION BY t.session_id
    ORDER BY (t.started_ms IS NOT NULL) DESC,
             t.priority DESC,
             CASE WHEN t.request_key LIKE 'user:%' OR t.request_key LIKE 'upload:%' THEN 0 ELSE 1 END,
             t.id ASC
   ) AS rn
  FROM turns t
  WHERE t.status='queued'
    AND (? OR (t.session_id=? AND (
      (t.started_ms IS NULL AND t.id>? AND
        (t.request_key LIKE 'user:%' OR t.request_key LIKE 'upload:%' OR t.request_key LIKE 'platform-setup:%'))
      OR t.request_key LIKE 'auto:env-release:%')))
 ) picked
 JOIN (
  SELECT t.id,t.session_id,t.message,coalesce(t.request_key,'') AS request_key,
   t.started_ms IS NOT NULL AS resuming,coalesce(m.profile,'') AS profile
  FROM turns t LEFT JOIN session_models m ON m.session_id=t.session_id
 ) t ON t.id=picked.id
 WHERE picked.rn=1
 ORDER BY picked.priority DESC,t.id ASC`, r.windowOpen, r.P.Info.MainID, r.startupCursor)
	if e != nil {
		return e
	}
	var queue []pendingTurn
	for rows.Next() {
		var q pendingTurn
		if e = rows.Scan(&q.id, &q.session, &q.msg, &q.key, &q.profile, &q.resuming); e != nil {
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
		var call helperCall
		if err == nil && isHelperRole(s.Role) {
			call, err = r.helperCallForTurn(q.id)
			if err == nil {
				s, err = r.P.SessionAtVersion(s, call.RequestVersion)
			}
		}
		if err == nil && s.ChallengeID != "" {
			if s.Role == "solver" {
				assignment, assignmentErr := r.P.SolverAssignmentBySession(s.ID)
				if assignmentErr == nil {
					exclusiveOwner, ownerErr := r.P.ActiveExclusiveAssignment(s.ChallengeID)
					if ownerErr != nil {
						return ownerErr
					}
					// Once an exclusive assignment is queued, no new parallel
					// Solver starts. Other already-running turns finish first.
					if exclusiveOwner != "" && exclusiveOwner != s.ID {
						continue
					}
					if assignment.Mode == "exclusive" {
						otherActive := false
						for _, v := range r.active {
							if v.session.ChallengeID == s.ChallengeID && v.session.Role == "solver" && v.session.ID != s.ID {
								otherActive = true
								break
							}
						}
						if otherActive {
							continue
						}
					}
				}
			}
			if isHelperRole(s.Role) && !r.helperRoleEnabled(s.Role) {
				if e := r.releaseQueuedHelperCall(q.id, "disabled", helperLabel(s.Role)+" 已关闭，本次未执行且不消耗调用次数。"); e != nil {
					return e
				}
				continue
			}
			state, e := r.control(s.ChallengeID)
			if e != nil {
				return e
			}
			// Once a manual answer is delivered the task jobs are gated,
			// but follow-up messages (including requests from Writeup) still
			// belong to their recipient. Do not resume old work assignments.
			if state.Verdict == "DELIVERED" && (strings.HasPrefix(q.key, "user:") || strings.HasPrefix(q.key, "upload:") || strings.HasPrefix(q.msg, "[会话消息，来源 ")) && s.Role != "writeup" {
				state.Verdict = ""
			}
			policyRole := s.Role
			if isHelperRole(s.Role) {
				policyRole = call.CallerRole
			}
			if (!o.Writeups && policyRole == "writeup") || !r.availableRole(s, state, policyRole) {
				continue
			}
			if !isHelperRole(s.Role) && r.sessionWaiting(s.ID, s.ChallengeID, s.Version) {
				continue
			}
		}
		if err == nil && !q.resuming && strings.HasPrefix(q.key, "intake:") {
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
		var cfg agent.Config
		var modelProfile string
		if isHelperRole(s.Role) {
			cfg, err = r.helperModelConfig(s.Role)
			modelProfile = q.profile
		} else {
			cfg, modelProfile, err = r.modelAssignment(s, q.profile)
		}
		if err != nil {
			// Preserve the message until configuration is supplied on reopen.
			r.mainEvent("needs_model", s, err.Error())
			continue
		}
		if isHelperRole(s.Role) {
			// GPT/Gemini helpers use the selected sub2api profile directly.
			// Vendor-specific DeepSeek compatibility wrappers never apply.
			cfg.DisableVendorOptimizations = true
		}
		started := time.Now().UnixMilli()
		claimed, err := r.P.StartTurn(s, q.id, started)
		if err != nil {
			return err
		}
		if !claimed {
			continue
		}
		if s.Role == "solver" {
			if err := r.P.SetSolverAssignmentState(s.ID, "running"); err != nil {
				return err
			}
		}
		if isHelperRole(s.Role) {
			if err := r.startHelperCall(q.id); err != nil {
				return err
			}
		}
		r.markPlatformTurnDelivered(q.key, started)
		ctx, cancel := context.WithCancelCause(r.ctx)
		q.preview = &livePreview{id: q.id, started: started}
		r.active[s.ID] = runningTurn{session: s, cancel: cancel, profile: modelProfile, preview: q.preview}
		r.wg.Add(1)
		go r.execute(ctx, s, cfg, modelProfile, q)
	}
	return nil
}
