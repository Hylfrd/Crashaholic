package runtime

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

type envLease struct {
	ID          string
	ChallengeID string
	Version     int
	UntilMS     int64
	CreatedMS   int64
	State       string
}

// ProcessEnvironments is called by the automatic-project coordinator after
// ordinary admission. It owns only challenge environment capacity: one lease
// per allocated platform environment, easy-first queue ordering, TTL expiry,
// and a two-step release so a freed slot is not reused before Main has had a
// chance to stop the old platform environment.
func (r *Runtime) ProcessEnvironments(snapshot AutoWorkSnapshot) error {
	if snapshot.Mode != "auto" || snapshot.Server == "" {
		return nil
	}
	canAllocate := !snapshot.Paused && snapshot.InWindow
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now().UnixMilli()
	var maxEnv, leaseMS int64
	if err := r.P.DB.QueryRow(`SELECT max_environments,lease_ms FROM environment_policy WHERE id=1`).Scan(&maxEnv, &leaseMS); err != nil {
		return err
	}
	if maxEnv < 1 {
		maxEnv = 1
	}
	if leaseMS <= 0 {
		leaseMS = 1200000
	}
	activeSet := map[string]bool{}
	for _, id := range snapshot.ActiveChallengeIDs {
		activeSet[id] = true
	}
	rows, err := r.P.DB.Query(`SELECT id,challenge_id,version,lease_until_ms,created_ms,state
 FROM environment_leases WHERE state IN ('active','releasing') ORDER BY created_ms,id`)
	if err != nil {
		return err
	}
	var leases []envLease
	for rows.Next() {
		var l envLease
		if err = rows.Scan(&l.ID, &l.ChallengeID, &l.Version, &l.UntilMS, &l.CreatedMS, &l.State); err != nil {
			rows.Close()
			return err
		}
		leases = append(leases, l)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}

	// First advance releasing leases whose cleanup turn has finished.
	for _, l := range leases {
		if l.State != "releasing" {
			continue
		}
		key := "auto:env-release:" + l.ID
		var status string
		err := r.P.DB.QueryRow(`SELECT status FROM turns WHERE request_key=?`, key).Scan(&status)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if errors.Is(err, sql.ErrNoRows) || status != "queued" && status != "running" {
			if _, err = r.P.DB.Exec(`UPDATE environment_leases SET state='released',released_ms=? WHERE id=? AND state='releasing'`, now, l.ID); err != nil {
				return err
			}
		}
	}

	// Expire active leases and enqueue exactly one platform-cleanup turn.
	for _, l := range leases {
		if l.State != "active" {
			continue
		}
		var c projectChallenge
		err := r.P.DB.QueryRow(`SELECT id,name,external_id,version FROM challenges WHERE id=?`, l.ChallengeID).Scan(&c.ID, &c.Name, &c.ExternalID, &c.Version)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		reason := ""
		requeue := false
		switch {
		case errors.Is(err, sql.ErrNoRows) || c.Version != l.Version:
			reason = "题目版本已变化"
		case !activeSet[l.ChallengeID]:
			reason = "题目已完成或已停止"
		case !canAllocate:
			reason = "赛程已关闭"
			requeue = true
		case l.UntilMS > 0 && l.UntilMS <= now:
			reason = "环境租约已到期"
			requeue = true
		}
		if reason == "" {
			continue
		}
		next := "released"
		if requeue {
			next = "queued"
		}
		if _, err = r.P.DB.Exec(`UPDATE environment_leases SET state='releasing' WHERE id=? AND state='active'`, l.ID); err != nil {
			return err
		}
		if _, err = r.P.DB.Exec(`UPDATE challenge_environment SET state=?,lease_id='',lease_until_ms=0,updated_ms=?
 WHERE challenge_id=? AND version=? AND state IN ('starting','ready','queued')`, next, now, l.ChallengeID, l.Version); err != nil {
			return err
		}
		if err = r.P.Emit("challenge_environment_released", l.ChallengeID, "", reason); err != nil {
			return err
		}
		if err = r.enqueueEnvironmentRelease(snapshot.Server, l, c.Name, c.ExternalID, reason, requeue); err != nil {
			return err
		}
	}

	var occupied int
	if err = r.P.DB.QueryRow(`SELECT count(*) FROM environment_leases WHERE state IN ('active','releasing')`).Scan(&occupied); err != nil {
		return err
	}
	capacity := int(maxEnv) - occupied
	if capacity <= 0 || !canAllocate {
		return nil
	}
	type queuedEnv struct {
		ChallengeID, ExternalID, Name string
		Version, Priority             int
		Reason, Static, Required      string
	}
	qrows, err := r.P.DB.Query(`SELECT e.challenge_id,c.external_id,c.name,e.version,e.priority,e.reason,e.static_summary,e.required_access
 FROM challenge_environment e JOIN challenges c ON c.id=e.challenge_id AND c.version=e.version
 WHERE e.state='queued' AND e.not_before_ms<=? AND c.source=? AND c.external_id<>''
 ORDER BY e.priority ASC,e.updated_ms ASC,e.rowid ASC LIMIT ?`, now, snapshot.Server, capacity+8)
	if err != nil {
		return err
	}
	var queued []queuedEnv
	for qrows.Next() {
		var q queuedEnv
		if err = qrows.Scan(&q.ChallengeID, &q.ExternalID, &q.Name, &q.Version, &q.Priority, &q.Reason, &q.Static, &q.Required); err != nil {
			qrows.Close()
			return err
		}
		queued = append(queued, q)
	}
	if err = errors.Join(qrows.Err(), qrows.Close()); err != nil {
		return err
	}
	for _, q := range queued {
		if capacity <= 0 {
			break
		}
		if !activeSet[q.ChallengeID] {
			continue
		}
		leaseID := uuid.NewString()
		// A start turn gets a bounded deadline; markEnvironmentReady extends
		// the same lease to the normal ready TTL once the environment lands.
		startDeadline := now + 5*60*1000
		if leaseMS < 5*60*1000 {
			startDeadline = now + leaseMS
		}
		if _, err = r.P.DB.Exec(`INSERT INTO environment_leases(id,challenge_id,version,lease_until_ms,created_ms,state)
 VALUES(?,?,?,?,?,'active')`, leaseID, q.ChallengeID, q.Version, startDeadline, now); err != nil {
			return err
		}
		if _, err = r.P.DB.Exec(`UPDATE challenge_environment SET state='starting',lease_id=?,lease_until_ms=?,updated_ms=?
 WHERE challenge_id=? AND version=? AND state='queued'`, leaseID, startDeadline, now, q.ChallengeID, q.Version); err != nil {
			return err
		}
		if err = r.P.Emit("challenge_environment_starting", q.ChallengeID, "", leaseID); err != nil {
			return err
		}
		msg := fmt.Sprintf("[环境调度租约 %s]\n调度器已把环境名额分配给题目 %s（external_id=%s，本地编号 %s，v%d，难度优先级 %d）。\n请求原因：%s\n需要访问：%s\n请使用本轮真实可用的平台 MCP 工具，只为这道题启动/获取容器环境；读取实际返回，成功后按同一 external_id 用 challenge_from_observation 登记 environment（真实返回，不要转述），Runtime 只更新 primary 环境槽位，不改变材料版本。\n若平台明确显示配额仍满或环境暂时无法启动，调用 environment_start_failed(external_id=%q, reason=\"真实原因\")。不要自行换题、不要为其他题启动环境、不要重复启动同一租约。",
			leaseID, q.Name, q.ExternalID, q.ChallengeID, q.Version, q.Priority,
			valueOrNone(q.Reason), valueOrNone(q.Required), q.ExternalID)
		main, serr := r.P.Session(r.P.Info.MainID)
		if serr != nil {
			return serr
		}
		if _, err = r.enqueuePriority(main, msg, "auto:env:"+leaseID, 60); err != nil {
			return err
		}
		capacity--
	}
	return nil
}

type projectChallenge struct {
	ID, Name, ExternalID string
	Version              int
}

func (r *Runtime) enqueueEnvironmentRelease(server string, l envLease, name, externalID, reason string, requeue bool) error {
	key := "auto:env-release:" + l.ID
	var exists int
	if err := r.P.DB.QueryRow(`SELECT count(*) FROM turns WHERE request_key=?`, key).Scan(&exists); err != nil {
		return err
	}
	if exists > 0 {
		return nil
	}
	msg := fmt.Sprintf("[环境租约释放 %s]\n题目 %s（external_id=%s）的租约已结束：%s。\n请使用实际平台工具释放/停止该题旧容器环境，避免继续占用后续题目的环境名额；不要影响其他题。%s\n完成后正常结束本轮。",
		l.ID, name, externalID, reason, map[bool]string{true: "调度器已把该题重新放回环境队列，等旧环境清理完毕并收到新的环境调度消息后再启动，不要在本回合自行重新启动。", false: "本题已完成或停止，不需要重新启动环境。"}[requeue])
	main, err := r.P.Session(r.P.Info.MainID)
	if err != nil {
		return err
	}
	_, err = r.enqueuePriority(main, msg, key, 40)
	return err
}

// ensureEnvironmentPolicy exists so tests or future settings can adjust the
// scheduler capacity without changing the default automatic policy table.
func (r *Runtime) setEnvironmentPolicy(maxEnvironments, leaseMS int64) error {
	if maxEnvironments < 1 || leaseMS < 1 {
		return errors.New("environment policy requires positive limits")
	}
	_, err := r.P.DB.Exec(`UPDATE environment_policy SET max_environments=?,lease_ms=?,updated_ms=? WHERE id=1`,
		maxEnvironments, leaseMS, time.Now().UnixMilli())
	return err
}

func envDetail(state string) string {
	return strings.TrimSpace(state)
}
