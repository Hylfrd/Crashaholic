package runtime

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// ResetEnvironment is the explicit repair path for a bad primary slot. It
// clears the slot before requeueing the challenge, so a stale or cross-bound
// connection can never be mistaken for a usable environment while Main is
// waiting for a fresh lease.
func (r *Engine) ResetEnvironment(server, challengeRef, reason string) (map[string]any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	server, challengeRef, reason = strings.TrimSpace(server), strings.TrimSpace(challengeRef), strings.TrimSpace(reason)
	if challengeRef == "" {
		return nil, errors.New("challenge_id 不能为空")
	}
	if reason == "" {
		reason = "环境槽位错误或连接已失效，由 Main 重置"
	}
	if len(reason) > 1000 {
		reason = excerpt(reason)
	}
	opts, err := r.Options()
	if err != nil {
		return nil, err
	}
	if server == "" {
		server = opts.Server
	}
	if opts.Server == "" || opts.Server != server {
		return nil, errors.New("项目平台绑定已变更，请重新读取当前题目")
	}
	var challengeID, name, externalID string
	var version int
	err = r.P.DB.QueryRow(`SELECT id,name,external_id,version FROM challenges
 WHERE source=? AND (id=? OR external_id=?)`, server, challengeRef, challengeRef).
		Scan(&challengeID, &name, &externalID, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errors.New("未找到当前平台的这道题")
	}
	if err != nil {
		return nil, err
	}
	complete, err := r.challengeComplete(challengeID)
	if err != nil {
		return nil, err
	}
	if complete {
		return nil, errors.New("本题已经完成，不需要重置环境")
	}
	var controlReason string
	var controlPaused int
	_ = r.P.DB.QueryRow(`SELECT reason,paused FROM challenge_control WHERE challenge_id=?`, challengeID).Scan(&controlReason, &controlPaused)
	if controlReason == "complete" || controlReason == "stopped" {
		return nil, errors.New("本题已经结束，不能重置环境")
	}

	oldSlot, oldSlotErr := r.P.EnvironmentSlot(challengeID, "primary")
	if oldSlotErr != nil && !errors.Is(oldSlotErr, sql.ErrNoRows) {
		return nil, oldSlotErr
	}
	slot, _, err := r.P.SetEnvironmentSlot(challengeID, "primary", "missing", "", "", reason, "main:environment_reset")
	if err != nil {
		return nil, err
	}

	now := time.Now().UnixMilli()
	var activeLease string
	err = r.P.DB.QueryRow(`SELECT id FROM environment_leases
 WHERE challenge_id=? AND state='active' ORDER BY created_ms DESC,id DESC LIMIT 1`, challengeID).Scan(&activeLease)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if activeLease != "" {
		if _, err = r.releaseEnvironmentLocked(server, challengeID, reason, now); err != nil {
			return nil, err
		}
	}

	if _, err = r.P.DB.Exec(`INSERT OR IGNORE INTO challenge_environment
 (challenge_id,version,expected,state,reason,detail,static_summary,required_access,requested_by,priority,ready,lease_id,lease_until_ms,not_before_ms,updated_ms)
 VALUES(?,?,1,'queued',?,?,'','','',2,0,'',0,0,?)`, challengeID, version, reason, reason, now); err != nil {
		return nil, err
	}
	if _, err = r.P.DB.Exec(`UPDATE challenge_environment SET expected=1,state='queued',ready=0,
 lease_id='',lease_until_ms=0,not_before_ms=0,detail=?,updated_ms=?
 WHERE challenge_id=? AND version=?`, reason, now, challengeID, version); err != nil {
		return nil, err
	}
	if _, err = r.P.DB.Exec(`UPDATE challenge_control SET reason=?,detail=?
 WHERE challenge_id=? AND reason NOT IN ('complete','stopped')`, ReasonWaitingEnvironment, reason, challengeID); err != nil {
		return nil, err
	}
	if err = r.P.Emit("challenge_environment_reset", challengeID, r.P.Info.MainID, reason); err != nil {
		return nil, err
	}
	r.signal()
	out := map[string]any{
		"challenge_id": challengeID, "external_id": externalID, "name": name,
		"status": "queued", "slot_revision": slot.Revision,
		"old_slot_state": "", "released_lease_id": activeLease,
	}
	if oldSlotErr == nil {
		out["old_slot_state"] = oldSlot.State
	}
	return out, nil
}
