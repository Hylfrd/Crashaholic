package runtime

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

type envLease struct {
	ID          string
	ChallengeID string
	Version     int
	UntilMS     int64
	CreatedMS   int64
	State       string
	Round       int
	BudgetMS    int64
	ExtensionMS int64
	LeaseReady  int
	Checkpoint  int64
}

// ProcessEnvironments is called by the automatic-project coordinator after
// ordinary admission. It enforces leases, TTL expiry, and two-step release;
// allocation choices belong to Main through container_board/allocate/release.
func (r *Engine) ProcessEnvironments(snapshot AutoWorkSnapshot) error {
	if snapshot.Mode != "auto" || snapshot.Server == "" {
		return nil
	}
	canAllocate := !snapshot.Paused && snapshot.InWindow
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now().UnixMilli()
	activeSet := map[string]bool{}
	for _, id := range snapshot.ActiveChallengeIDs {
		activeSet[id] = true
	}
	rows, err := r.P.DB.Query(`SELECT id,challenge_id,version,lease_until_ms,created_ms,state,
 round,budget_ms,extension_ms,lease_ready,checkpoint_ms
 FROM environment_leases WHERE state IN ('active','releasing') ORDER BY created_ms,id`)
	if err != nil {
		return err
	}
	var leases []envLease
	for rows.Next() {
		var l envLease
		if err = rows.Scan(&l.ID, &l.ChallengeID, &l.Version, &l.UntilMS, &l.CreatedMS, &l.State,
			&l.Round, &l.BudgetMS, &l.ExtensionMS, &l.LeaseReady, &l.Checkpoint); err != nil {
			rows.Close()
			return err
		}
		leases = append(leases, l)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}

	// First advance releasing leases whose cleanup turn has finished.
	var releasedNow []envLease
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
			releasedNow = append(releasedNow, l)
		}
	}
	// A Main-approved handoff is executed only after the old platform cleanup
	// finished. The decision stays durable in environment_handoffs.
	for _, l := range releasedNow {
		var challengeID string
		var version int
		err := r.P.DB.QueryRow(`SELECT challenge_id,version FROM environment_handoffs WHERE lease_id=?`, l.ID).Scan(&challengeID, &version)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if _, err = r.P.DB.Exec(`DELETE FROM environment_handoffs WHERE lease_id=?`, l.ID); err != nil {
			return err
		}
		if canAllocate && snapshot.Server != "" {
			if _, _, grantErr := r.grantEnvironmentLocked(snapshot.Server, challengeID, now); grantErr != nil {
				// The request stays queued and the normal resource-board review
				// gives Main the new facts instead of silently choosing another.
				_, _ = r.P.DB.Exec(`UPDATE challenge_environment SET updated_ms=? WHERE challenge_id=? AND version=? AND state='queued'`, now, challengeID, version)
				continue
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
			switch l.Round {
			case 1:
				reason = "第一轮单容器时间已到期"
			case 2:
				reason = "第二轮动态攻坚时间片已到期"
			default:
				reason = "环境租约已到期"
			}
			requeue = true
		}
		if reason == "" && canAllocate && l.Round == 1 && l.LeaseReady != 0 && l.ExtensionMS == 0 &&
			l.UntilMS > now && l.UntilMS-now <= containerExtensionWindowMS {
			if err = r.notifyFirstRoundCheckpoint(l, now); err != nil {
				return err
			}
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

	return r.notifyEnvironmentDecision(snapshot.Server, canAllocate)
}

type projectChallenge struct {
	ID, Name, ExternalID string
	Version              int
}

func (r *Engine) enqueueEnvironmentRelease(server string, l envLease, name, externalID, reason string, requeue bool) error {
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

func envDetail(state string) string {
	return strings.TrimSpace(state)
}
