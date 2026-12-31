package runtime

import (
	"errors"
	"fmt"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/project"
)

func (r *Runtime) Import(in project.Input) (project.Challenge, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	local := in.Source == "" || in.Source == "manual"
	fromPlatform := !local || (r.P.Info.Mode == "auto" && in.ExternalID != "")
	if fromPlatform && !r.live(in.Source) {
		return project.Challenge{}, false, errors.New("contest is not live or source changed")
	}
	if in.Source == "" && in.ID == "" {
		in.Source = "manual"
	}
	if err := checkManifest(in); err != nil {
		return project.Challenge{}, false, err
	}
	environment := append([]byte(nil), in.Environment...)
	// Environment connections are mutable runtime resources, not immutable
	// challenge material. Persist them in the primary slot below without
	// changing the source snapshot digest or creating a source version.
	in.Environment = nil
	c, changed, err := r.P.Import(in)
	if err != nil {
		return c, false, err
	}
	if len(environment) > 0 {
		slot, _, e := r.P.SetEnvironmentSlot(c.ID, "primary", "ready", "platform", string(environment), "", "platform")
		if e != nil {
			return c, changed, e
		}
		if e = r.markEnvironmentReady(c, project.Input{Environment: environment}, ""); e != nil {
			return c, changed, e
		}
		if _, e = r.resumeEnvironmentSlot(c, slot); e != nil {
			return c, changed, e
		}
		r.progress(c.ID, fmt.Sprintf("%s · 环境槽位 %s revision=%d 已就绪", c.Name, slot.Slot, slot.Revision))
	}
	err = r.intake(c)
	return c, changed, err
}
func (r *Runtime) recoverInputs() error {
	all, err := r.P.Challenges()
	if err != nil {
		return err
	}
	for _, c := range all {
		if err := r.intake(c); err != nil {
			return err
		}
	}
	return nil
}

// One triage session and one intake message per source revision. A restart
// between publishing the files and queuing the turn repairs the missing turn.
func (r *Runtime) intake(c project.Challenge) error {
	if _, err := r.P.DB.Exec("INSERT OR IGNORE INTO challenge_control(challenge_id) VALUES(?)", c.ID); err != nil {
		return err
	}
	if err := r.promoteSkeleton(c); err != nil {
		return err
	}
	if c.Version > 1 {
		if err := r.expireWaits(c.ID, c.Version); err != nil {
			return err
		}
	}
	key := fmt.Sprintf("intake:%s:%d", c.ID, c.Version)
	var seen int
	if e := r.P.DB.QueryRow("SELECT count(*) FROM turns WHERE request_key=?", key).Scan(&seen); e != nil || seen > 0 {
		return e
	}
	// A recovered publication may have lost files before its first intake.
	// Verify the whole snapshot before creating the first reader.
	hasEnvironment := false
	if c.ExternalID != "" {
		in, e := r.P.Input(c.ID)
		if e == nil {
			e = checkManifest(in)
		}
		if e != nil {
			r.progress(c.ID, c.Name+" · 原件校验失败，未派发")
			_, e = r.P.DB.Exec("UPDATE challenge_control SET reason='needs_human',detail='原件校验失败' WHERE challenge_id=? AND reason=''", c.ID)
			return e
		}
		if _, slotErr := r.P.EnvironmentSlot(c.ID, "primary"); slotErr != nil && len(in.Environment) > 0 {
			if _, _, migrateErr := r.P.SetEnvironmentSlot(c.ID, "primary", "ready", "legacy_source", string(in.Environment), "", "legacy"); migrateErr != nil {
				return migrateErr
			}
			if err := r.markEnvironmentReady(c, in, ""); err != nil {
				return err
			}
		}
	} else if in, e := r.P.Input(c.ID); e == nil && len(in.Environment) > 0 {
		if _, slotErr := r.P.EnvironmentSlot(c.ID, "primary"); slotErr != nil {
			if _, _, migrateErr := r.P.SetEnvironmentSlot(c.ID, "primary", "ready", "legacy_source", string(in.Environment), "", "legacy"); migrateErr != nil {
				return migrateErr
			}
			if err := r.markEnvironmentReady(c, in, ""); err != nil {
				return err
			}
		}
	}
	if slot, e := r.P.EnvironmentSlot(c.ID, "primary"); e == nil && slot.State == "ready" {
		hasEnvironment = true
	}
	sessions, err := r.P.Sessions(c.ID)
	if err != nil {
		return err
	}
	var s project.Session
	for _, v := range sessions {
		if v.Role == "triage" {
			s = v
			break
		}
	}
	if s.ID == "" {
		s, err = r.P.NewSession(c.ID, r.P.Info.MainID, "triage")
		if err != nil {
			return err
		}
	}
	msg := fmt.Sprintf("题目 %s (%s) 已收到第 %d 版材料。请盘点 source，按需求分派。", c.Name, c.Category, c.Version)
	if hasEnvironment {
		msg += " 本题 primary 环境槽位已就绪；需要连接数据时调用 read_environment，不要等待新的材料版本。"
	}
	if c.Version > 1 {
		// A version change never replays old queued assignments or reports.
		if _, err = r.P.DB.Exec(`UPDATE challenge_control SET reason='',detail='' WHERE challenge_id=? AND reason IN ('complete','needs_human',?) AND NOT EXISTS(SELECT 1 FROM current_flags WHERE challenge_id=? AND status='ACCEPTED')`, c.ID, ReasonWaitingEnvironment, c.ID); err != nil {
			return err
		}
		if _, err = r.P.DB.Exec(`UPDATE turns SET status='superseded',finished_ms=? WHERE status='queued' AND session_id IN (SELECT id FROM sessions WHERE challenge_id=? AND version<>? AND role NOT IN ('gpt_helper','gemini_helper')) AND coalesce(request_key,'') NOT LIKE 'user:%' AND coalesce(request_key,'') NOT LIKE 'upload:%'`, time.Now().UnixMilli(), c.ID, c.Version); err != nil {
			return err
		}
		for _, other := range sessions {
			if other.ID != s.ID {
				r.mainEvent("source_available", other, msg)
			}
		}
	}
	turn, err := r.enqueue(s, msg, key)
	if err == nil && turn != 0 {
		r.progress(c.ID, fmt.Sprintf("%s · v%d 已入队", c.Name, c.Version))
	}
	return err
}
