package runtime

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	containerExtensionWindowMS = 3 * 60 * 1000
	minContainerExtensionMS    = 60 * 1000
	maxContainerExtensionMS    = 180 * 1000
)

// EnvironmentPolicySnapshot is the complete container-time policy exposed to
// Auto configuration and project settings. LeaseSeconds is the legacy fixed
// TTL; FirstRoundSeconds enables two-round dynamic scheduling when non-zero.
type EnvironmentPolicySnapshot struct {
	MaxEnvironments   int64 `json:"max_environments"`
	LeaseSeconds      int64 `json:"lease_seconds"`
	FirstRoundSeconds int64 `json:"first_round_seconds"`
}

// EnvironmentBoard is the compact fact set Main uses to allocate automatic
// project environments. It intentionally contains no duration or difficulty
// prediction.
func (r *Engine) EnvironmentBoard(server string) (map[string]any, error) {
	server = strings.TrimSpace(server)
	if server == "" {
		return nil, errors.New("当前项目没有绑定平台")
	}
	var maxEnv, leaseMS, firstRoundMS int64
	if err := r.P.DB.QueryRow(`SELECT max_environments,lease_ms,first_round_ms FROM environment_policy WHERE id=1`).Scan(&maxEnv, &leaseMS, &firstRoundMS); err != nil {
		return nil, err
	}
	rows, err := r.P.DB.Query(`SELECT l.id,l.challenge_id,coalesce(c.external_id,''),coalesce(c.name,''),l.version,l.state,
 coalesce(e.state,''),coalesce(e.ready,0),coalesce(e.reason,''),l.lease_until_ms,
 l.round,l.budget_ms,l.extension_ms,l.lease_ready,l.checkpoint_ms
 FROM environment_leases l
 LEFT JOIN challenges c ON c.id=l.challenge_id
 LEFT JOIN challenge_environment e ON e.challenge_id=l.challenge_id AND e.version=l.version
 WHERE l.state IN ('active','releasing') ORDER BY l.created_ms,l.id`)
	if err != nil {
		return nil, err
	}
	var occupied []map[string]any
	used := 0
	for rows.Next() {
		var leaseID, challengeID, externalID, name, leaseState, envState, reason string
		var version, ready, round, leaseReady int
		var until, budget, extension, checkpoint int64
		if err := rows.Scan(&leaseID, &challengeID, &externalID, &name, &version, &leaseState, &envState, &ready, &reason, &until,
			&round, &budget, &extension, &leaseReady, &checkpoint); err != nil {
			rows.Close()
			return nil, err
		}
		used++
		item := map[string]any{
			"lease_id": leaseID, "challenge_id": challengeID, "external_id": externalID,
			"name": name, "version": version, "lease_state": leaseState,
			"environment_state": envState, "ready": ready != 0,
			"reason": reason, "lease_until_ms": until, "health": "unverified",
			"round": round, "round_budget_ms": budget, "extension_ms": extension,
			"extension_used": extension != 0, "lease_ready": leaseReady != 0,
		}
		if until > 0 {
			remaining := until - time.Now().UnixMilli()
			if remaining < 0 {
				remaining = 0
			}
			item["remaining_ms"] = remaining
			item["extension_available"] = round == 1 && leaseReady != 0 && extension == 0 && remaining <= containerExtensionWindowMS
		} else {
			item["extension_available"] = false
		}
		occupied = append(occupied, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	queueRows, err := r.P.DB.Query(`SELECT e.challenge_id,c.external_id,c.name,e.version,e.ready,e.state,
 e.reason,e.detail,e.static_summary,e.required_access,e.requested_by,e.priority,e.not_before_ms,e.updated_ms
 FROM challenge_environment e JOIN challenges c ON c.id=e.challenge_id AND c.version=e.version
 WHERE e.state='queued' AND c.source=? AND c.external_id<>''
 ORDER BY e.ready DESC,e.not_before_ms ASC,e.updated_ms ASC,e.rowid ASC`, server)
	if err != nil {
		return nil, err
	}
	waiting := []map[string]any{}
	for queueRows.Next() {
		var challengeID, externalID, name, state, reason, detail, staticSummary, required, requestedBy string
		var version, ready, priority int
		var notBefore, updated int64
		if err := queueRows.Scan(&challengeID, &externalID, &name, &version, &ready, &state,
			&reason, &detail, &staticSummary, &required, &requestedBy, &priority, &notBefore, &updated); err != nil {
			queueRows.Close()
			return nil, err
		}
		waiting = append(waiting, map[string]any{
			"challenge_id": challengeID, "external_id": externalID, "name": name, "version": version,
			"ready": ready != 0, "state": state, "reason": reason, "detail": detail,
			"static_summary": staticSummary, "required_access": required, "requested_by": requestedBy,
			"legacy_priority": priority, "not_before_ms": notBefore, "updated_ms": updated,
		})
	}
	if err := queueRows.Err(); err != nil {
		queueRows.Close()
		return nil, err
	}
	queueRows.Close()
	available := int(maxEnv) - used
	if available < 0 {
		available = 0
	}
	return map[string]any{
		"server": server, "capacity": maxEnv, "occupied": used, "available": available,
		"lease_ms": leaseMS, "occupied_environments": occupied, "waiting": waiting,
		"first_round_ms": firstRoundMS, "first_round_seconds": firstRoundMS / 1000,
		"first_round_configured": firstRoundMS > 0,
		"extension_window_ms":    containerExtensionWindowMS,
		"health_note":            "health 未经独立探测时为 unverified，不能把槽位 ready 当作服务健康证明",
	}, nil
}

// AllocateEnvironment executes a grant already chosen by automatic Main.
// It never selects a queued challenge on Main's behalf.
func (r *Engine) AllocateEnvironment(server, challengeID, replaceChallengeID string) (map[string]any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	server, challengeID, replaceChallengeID = strings.TrimSpace(server), strings.TrimSpace(challengeID), strings.TrimSpace(replaceChallengeID)
	if challengeID == "" {
		return nil, errors.New("challenge_id 不能为空")
	}
	opts, err := r.Options()
	if err != nil {
		return nil, err
	}
	if opts.Server == "" || opts.Server != server {
		return nil, errors.New("项目平台绑定已变更，请重新查看容器资源板")
	}
	if !r.runOpen(opts) {
		return nil, errors.New("项目当前不在运行窗口")
	}
	now := time.Now().UnixMilli()
	if replaceChallengeID != "" {
		if replaceChallengeID == challengeID {
			return nil, errors.New("不能把名额转移给同一个题目")
		}
		oldLease, err := r.releaseEnvironmentLocked(server, replaceChallengeID, "Main 将环境名额转移给另一个题目", now)
		if err != nil {
			return nil, err
		}
		var version int
		if err := r.P.DB.QueryRow(`SELECT version FROM challenges WHERE id=? AND source=? AND external_id<>''`, challengeID, server).Scan(&version); err != nil {
			return nil, errors.New("未找到要分配的自动平台题目")
		}
		if _, err := r.P.DB.Exec(`INSERT INTO environment_handoffs(lease_id,challenge_id,version,created_ms) VALUES(?,?,?,?)
 ON CONFLICT(lease_id) DO UPDATE SET challenge_id=excluded.challenge_id,version=excluded.version,created_ms=excluded.created_ms`,
			oldLease, challengeID, version, now); err != nil {
			return nil, err
		}
		return map[string]any{"status": "waiting_release", "challenge_id": challengeID,
			"replacement_for": replaceChallengeID, "releasing_lease_id": oldLease}, nil
	}
	leaseID, until, err := r.grantEnvironmentLocked(server, challengeID, now)
	if err != nil {
		return nil, err
	}
	return map[string]any{"status": "starting", "challenge_id": challengeID,
		"lease_id": leaseID, "lease_until_ms": until}, nil
}

// ReleaseEnvironment hands an occupied automatic environment back to the
// runtime for platform cleanup and later reallocation.
func (r *Engine) ReleaseEnvironment(server, challengeID, reason string) (map[string]any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	opts, err := r.Options()
	if err != nil {
		return nil, err
	}
	server, challengeID = strings.TrimSpace(server), strings.TrimSpace(challengeID)
	if opts.Server == "" || opts.Server != server {
		return nil, errors.New("项目平台绑定已变更，请重新查看容器资源板")
	}
	leaseID, err := r.releaseEnvironmentLocked(server, challengeID, strings.TrimSpace(reason), time.Now().UnixMilli())
	if err != nil {
		return nil, err
	}
	return map[string]any{"status": "releasing", "challenge_id": challengeID, "lease_id": leaseID}, nil
}

func (r *Engine) environmentPolicy() (int64, int64, error) {
	maxEnv, leaseMS, _, err := r.environmentPolicySettings()
	return maxEnv, leaseMS, err
}

func (r *Engine) environmentPolicySettings() (maxEnv, leaseMS, firstRoundMS int64, err error) {
	err = r.P.DB.QueryRow(`SELECT max_environments,lease_ms,first_round_ms FROM environment_policy WHERE id=1`).
		Scan(&maxEnv, &leaseMS, &firstRoundMS)
	return
}

// EnvironmentPolicy returns the explicit automatic-project container policy.
// Zero capacity means Main has not configured capacity yet; zero lease means
// no time-based expiry (Main/runtime release still applies).
func (r *Engine) EnvironmentPolicy() (maxEnvironments, leaseMS int64, err error) {
	return r.environmentPolicy()
}

// EnvironmentPolicySettings returns capacity, legacy fixed TTL, and the
// two-round first-round budget in milliseconds.
func (r *Engine) EnvironmentPolicySettings() (maxEnvironments, leaseMS, firstRoundMS int64, err error) {
	return r.environmentPolicySettings()
}

// EnvironmentPolicySnapshot is the seconds-oriented form used by settings
// clients.
func (r *Engine) EnvironmentPolicySnapshot() (EnvironmentPolicySnapshot, error) {
	maxEnv, leaseMS, firstRoundMS, err := r.environmentPolicySettings()
	if err != nil {
		return EnvironmentPolicySnapshot{}, err
	}
	return EnvironmentPolicySnapshot{
		MaxEnvironments: maxEnv, LeaseSeconds: leaseMS / 1000, FirstRoundSeconds: firstRoundMS / 1000,
	}, nil
}

func (r *Engine) ConfigureEnvironmentPolicy(maxEnvironments, leaseMS int64) error {
	_, _, firstRoundMS, err := r.environmentPolicySettings()
	if err != nil {
		return err
	}
	return r.ConfigureEnvironmentPolicySettings(maxEnvironments, leaseMS, firstRoundMS)
}

// ConfigureEnvironmentPolicySettings updates all container-time settings in
// one transaction. A zero first-round duration keeps the legacy fixed-TTL
// behavior; a positive value enables the two-round dynamic scheduler.
func (r *Engine) ConfigureEnvironmentPolicySettings(maxEnvironments, leaseMS, firstRoundMS int64) error {
	if maxEnvironments < 0 || leaseMS < 0 || firstRoundMS < 0 {
		return errors.New("容器容量和租约时间不能为负数")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	_, err := r.P.DB.Exec(`UPDATE environment_policy SET max_environments=?,lease_ms=?,first_round_ms=?,updated_ms=? WHERE id=1`,
		maxEnvironments, leaseMS, firstRoundMS, time.Now().UnixMilli())
	if err == nil {
		r.signal()
	}
	return err
}

func (r *Engine) environmentOccupied() (int, error) {
	var occupied int
	err := r.P.DB.QueryRow(`SELECT count(*) FROM environment_leases WHERE state IN ('active','releasing')`).Scan(&occupied)
	return occupied, err
}

func (r *Engine) grantEnvironmentLocked(server, challengeID string, now int64) (string, int64, error) {
	maxEnv, leaseMS, firstRoundMS, err := r.environmentPolicySettings()
	if err != nil {
		return "", 0, err
	}
	if maxEnv <= 0 {
		return "", 0, errors.New("容器容量尚未配置")
	}
	occupied, err := r.environmentOccupied()
	if err != nil {
		return "", 0, err
	}
	if occupied >= int(maxEnv) {
		return "", 0, errors.New("没有空闲环境名额；如需抢占，请在 allocate 中指定 replace_challenge_id")
	}
	var name, externalID, state string
	var version int
	var notBefore int64
	err = r.P.DB.QueryRow(`SELECT c.name,c.external_id,c.version,e.state,e.not_before_ms
 FROM challenges c JOIN challenge_environment e ON e.challenge_id=c.id AND e.version=c.version
 WHERE c.id=? AND c.source=? AND c.external_id<>''`, challengeID, server).Scan(&name, &externalID, &version, &state, &notBefore)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, errors.New("该题没有待分配的自动环境请求")
	}
	if err != nil {
		return "", 0, err
	}
	if state != "queued" {
		return "", 0, fmt.Errorf("环境请求当前状态为 %s，不能分配", state)
	}
	if notBefore > now {
		return "", 0, fmt.Errorf("该题平台启动失败后的冷却尚未结束，还需等待 %d 秒", (notBefore-now+999)/1000)
	}
	leaseID := uuid.NewString()
	round := 0
	budgetMS := leaseMS
	if firstRoundMS > 0 {
		var firstReady int
		if err := r.P.DB.QueryRow(`SELECT count(*) FROM environment_leases
 WHERE challenge_id=? AND version=? AND round=1 AND lease_ready=1`, challengeID, version).Scan(&firstReady); err != nil {
			return "", 0, err
		}
		round = 1
		if firstReady > 0 {
			round = 2
			budgetMS, err = r.secondRoundBudgetLocked(server, now, firstRoundMS, maxEnv)
			if err != nil {
				return "", 0, err
			}
		} else {
			budgetMS = firstRoundMS
		}
	}
	// Startup gets at most five minutes (or the whole configured slice when it
	// is shorter). markEnvironmentReady starts the real lease budget from the
	// moment the instance becomes usable, so slow platform startup does not
	// silently consume first-round solve time.
	startDeadline := int64(0)
	if firstRoundMS > 0 {
		startDeadline = now + 5*60*1000
		if budgetMS > 0 && budgetMS < 5*60*1000 {
			startDeadline = now + budgetMS
		}
		startDeadline = r.clampLeaseDeadlineLocked(startDeadline)
	} else if leaseMS > 0 {
		startDeadline = now + 5*60*1000
		if leaseMS < 5*60*1000 {
			startDeadline = now + leaseMS
		}
	}
	if _, err := r.P.DB.Exec(`INSERT INTO environment_leases
 (id,challenge_id,version,lease_until_ms,created_ms,state,round,budget_ms)
 VALUES(?,?,?,?,?,'active',?,?)`, leaseID, challengeID, version, startDeadline, now, round, budgetMS); err != nil {
		return "", 0, err
	}
	if _, err := r.P.DB.Exec(`UPDATE challenge_environment SET state='starting',lease_id=?,lease_until_ms=?,updated_ms=?
 WHERE challenge_id=? AND version=? AND state='queued'`, leaseID, startDeadline, now, challengeID, version); err != nil {
		return "", 0, err
	}
	if err := r.P.Emit("challenge_environment_starting", challengeID, "", leaseID); err != nil {
		return "", 0, err
	}
	roundText := "兼容固定租约"
	if round == 1 {
		roundText = fmt.Sprintf("第一轮（就绪后预算 %.1f 分钟）", float64(budgetMS)/60000)
	} else if round == 2 {
		roundText = fmt.Sprintf("第二轮动态攻坚（就绪后预算约 %.1f 分钟，届时按剩余时间重算）", float64(budgetMS)/60000)
	}
	msg := fmt.Sprintf("[环境调度租约 %s]\nMain 已把环境名额分配给题目 %s（external_id=%s，本地编号 %s，v%d），阶段：%s。\n请使用本轮真实可用的平台工具，只为这道题启动/获取容器环境；读取实际返回，成功后按同一 external_id 用 challenge_from_observation 登记 environment。Engine 只更新 primary 环境槽位，不改变材料版本。\n若平台明确显示配额仍满或环境暂时无法启动，调用 environment_start_failed(external_id=%q, reason=\"真实原因\")。不要自行换题、不要为其他题启动环境、不要重复启动同一租约。",
		leaseID, name, externalID, challengeID, version, roundText, externalID)
	main, err := r.P.Session(r.P.Info.MainID)
	if err != nil {
		return "", 0, err
	}
	// A granted lease must start its environment before any further
	// resource-board review can run on the single Main session.
	if _, err := r.enqueuePriority(main, msg, "auto:env:"+leaseID, 90); err != nil {
		return "", 0, err
	}
	return leaseID, startDeadline, nil
}

// secondRoundBudgetLocked computes one fair second-round wave from the actual
// remaining competition time:
//
//	remaining time / ceil(remaining unfinished challenges / capacity)
//
// An unscheduled/manual-open project has no finite remainder and falls back to
// the configured first-round duration as a bounded attack slice.
func (r *Engine) secondRoundBudgetLocked(server string, now, fallbackMS, maxEnv int64) (int64, error) {
	opts, err := r.Options()
	if err != nil {
		return 0, err
	}
	if opts.End <= 0 || opts.End <= now {
		if fallbackMS > 0 {
			return fallbackMS, nil
		}
		return 0, errors.New("没有可计算的剩余赛程时间")
	}
	if maxEnv <= 0 {
		maxEnv = 1
	}
	var remaining int64
	if err := r.P.DB.QueryRow(`SELECT count(*)
 FROM challenges c
 LEFT JOIN flag_progress fp ON fp.challenge_id=c.id
 LEFT JOIN challenge_control cc ON cc.challenge_id=c.id
 WHERE c.source=? AND c.external_id<>''
   AND coalesce(fp.is_completed,0)=0
   AND coalesce(cc.reason,'') NOT IN ('complete','cancelled')`, server).Scan(&remaining); err != nil {
		return 0, err
	}
	if remaining < 1 {
		remaining = 1
	}
	waves := (remaining + maxEnv - 1) / maxEnv
	if waves < 1 {
		waves = 1
	}
	left := opts.End - now
	budget := left / waves
	if budget < 1 {
		budget = 1
	}
	if budget > left {
		budget = left
	}
	return budget, nil
}

func (r *Engine) clampLeaseDeadlineLocked(deadline int64) int64 {
	opts, err := r.Options()
	if err == nil && opts.End > 0 && deadline > opts.End {
		return opts.End
	}
	return deadline
}

// notifyFirstRoundCheckpoint wakes the per-challenge Command once, in the
// final three minutes of its first-round slice, with a structured opportunity
// to request one evidence-based extension. If the challenge has no Command
// yet, the leader role cannot request an extension and the checkpoint is
// intentionally left unmaterialized.
func (r *Engine) notifyFirstRoundCheckpoint(l envLease, now int64) error {
	if l.Checkpoint != 0 {
		return nil
	}
	ownerID, _, err := r.challengeOwner(l.ChallengeID)
	if err != nil {
		return err
	}
	owner, err := r.P.Session(ownerID)
	if err != nil {
		return err
	}
	if owner.Role != "command" {
		return nil
	}
	remaining := l.UntilMS - now
	if remaining < 0 {
		remaining = 0
	}
	msg := fmt.Sprintf("[容器时间检查点 %s]\n本题第一轮单容器时间只剩约 %d 秒。若已经有明确、可验证的收尾证据，请由 Command 调用 request_container_extension：填写已完成到哪一步 completed、剩下哪个具体动作 remaining_step、预计 60-180 秒 requested_seconds，并可附 evidence 或产物引用。每题只能续期一次，宿主自动批准或拒绝，不会询问用户，也不会改变其他题目的期限。若没有明确证据，不要申请，请保存 checkpoint 并正常释放；到期后调度器会释放旧容器并把本题作为第二轮未完题重新排队。",
		l.ID, (remaining+999)/1000)
	if _, err := r.enqueuePriority(owner, msg, "auto:env-checkpoint:"+l.ID, 95); err != nil {
		return err
	}
	_, err = r.P.DB.Exec(`UPDATE environment_leases SET checkpoint_ms=? WHERE id=? AND checkpoint_ms=0`, now, l.ID)
	return err
}

// RequestContainerExtension applies the bounded extension policy selected for
// two-round container scheduling. It is deliberately available only to the
// per-challenge Command, only during the final three minutes of a ready first
// round, and at most once per lease.
func (r *Engine) RequestContainerExtension(sessionID string, requestedSeconds int64, completed, remainingStep, evidence string) (map[string]any, error) {
	s, err := r.P.Session(sessionID)
	if err != nil {
		return nil, err
	}
	if s.Role != "command" || s.ChallengeID == "" {
		return nil, errors.New("只有本题 Command 可以申请第一轮容器续期")
	}
	completed, remainingStep, evidence = strings.TrimSpace(completed), strings.TrimSpace(remainingStep), strings.TrimSpace(evidence)
	if completed == "" || remainingStep == "" {
		return nil, errors.New("completed 和 remaining_step 都必须填写具体证据与下一步动作")
	}
	if len(completed) > 4000 || len(remainingStep) > 2000 || len(evidence) > 4000 {
		return nil, errors.New("续期证据过长")
	}
	requestedMS := requestedSeconds * 1000
	if requestedMS < minContainerExtensionMS || requestedMS > maxContainerExtensionMS {
		return nil, errors.New("requested_seconds 必须在 60 到 180 秒之间")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now().UnixMilli()
	opts, err := r.Options()
	if err != nil {
		return nil, err
	}
	if !r.runOpen(opts) || (opts.End > 0 && opts.End <= now) {
		return map[string]any{"status": "rejected", "reason": "项目当前不在运行窗口"}, nil
	}
	var l envLease
	err = r.P.DB.QueryRow(`SELECT l.id,l.challenge_id,l.version,l.lease_until_ms,l.created_ms,l.state,
 l.round,l.budget_ms,l.extension_ms,l.lease_ready,l.checkpoint_ms
 FROM environment_leases l
 JOIN challenges c ON c.id=l.challenge_id AND c.version=l.version
 WHERE l.challenge_id=? AND l.state='active' ORDER BY l.created_ms DESC LIMIT 1`, s.ChallengeID).
		Scan(&l.ID, &l.ChallengeID, &l.Version, &l.UntilMS, &l.CreatedMS, &l.State,
			&l.Round, &l.BudgetMS, &l.ExtensionMS, &l.LeaseReady, &l.Checkpoint)
	if errors.Is(err, sql.ErrNoRows) {
		return map[string]any{"status": "rejected", "reason": "当前没有活动容器租约"}, nil
	}
	if err != nil {
		return nil, err
	}
	if l.Round != 1 || l.LeaseReady == 0 {
		return map[string]any{"status": "rejected", "reason": "只有已就绪的第一轮容器可以申请续期"}, nil
	}
	if l.ExtensionMS > 0 {
		return map[string]any{"status": "rejected", "reason": "本题第一轮已经使用过续期，每题最多一次"}, nil
	}
	remaining := l.UntilMS - now
	if remaining <= 0 || remaining > containerExtensionWindowMS {
		return map[string]any{
			"status": "rejected", "reason": "只能在第一轮到期前最后 3 分钟内申请续期",
			"remaining_ms": max(int64(0), remaining),
		}, nil
	}
	grantMS := requestedMS
	if opts.End > 0 {
		room := opts.End - now
		if room < minContainerExtensionMS {
			return map[string]any{"status": "rejected", "reason": "赛程剩余时间不足 60 秒"}, nil
		}
		if grantMS > room {
			grantMS = room
		}
	}
	newUntil := l.UntilMS + grantMS
	if opts.End > 0 && newUntil > opts.End {
		newUntil = opts.End
		grantMS = newUntil - l.UntilMS
	}
	if grantMS < minContainerExtensionMS {
		return map[string]any{"status": "rejected", "reason": "赛程剩余时间不足以批准续期"}, nil
	}
	tx, err := r.P.DB.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE environment_leases
 SET extension_ms=?,lease_until_ms=?,checkpoint_ms=CASE WHEN checkpoint_ms=0 THEN ? ELSE checkpoint_ms END
 WHERE id=? AND state='active' AND round=1 AND lease_ready=1 AND extension_ms=0`, grantMS, newUntil, now, l.ID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return map[string]any{"status": "rejected", "reason": "租约状态已变化，续期未批准"}, nil
	}
	if _, err = tx.Exec(`UPDATE challenge_environment SET lease_until_ms=?,updated_ms=?
 WHERE challenge_id=? AND version=? AND lease_id=?`, newUntil, now, l.ChallengeID, l.Version, l.ID); err != nil {
		return nil, err
	}
	detail := fmt.Sprintf("round=1 extension_ms=%d lease_until_ms=%d completed=%s remaining_step=%s evidence=%s",
		grantMS, newUntil, limitText(completed, 500), limitText(remainingStep, 300), limitText(evidence, 300))
	if err = emitTx(tx, "challenge_environment_extended", l.ChallengeID, s.ID, detail); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	r.signal()
	return map[string]any{
		"status": "approved", "lease_id": l.ID, "round": 1,
		"extension_ms": grantMS, "lease_until_ms": newUntil,
		"extension_used": true, "message": "第一轮短续期已由宿主自动批准；该时间来自剩余赛程，不会延长其他题期限。",
	}, nil
}

func (r *Engine) releaseEnvironmentLocked(server, challengeID, reason string, now int64) (string, error) {
	var leaseID, challengeName, externalID string
	var version int
	err := r.P.DB.QueryRow(`SELECT l.id,c.name,c.external_id,l.version
 FROM environment_leases l JOIN challenges c ON c.id=l.challenge_id
 WHERE l.challenge_id=? AND l.state='active' AND c.source=? ORDER BY l.created_ms DESC LIMIT 1`,
		challengeID, server).Scan(&leaseID, &challengeName, &externalID, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errors.New("该题当前没有可释放的活动环境租约")
	}
	if err != nil {
		return "", err
	}
	if reason == "" {
		reason = "Main 主动释放环境名额"
	}
	if _, err := r.P.DB.Exec(`UPDATE environment_leases SET state='releasing' WHERE id=? AND state='active'`, leaseID); err != nil {
		return "", err
	}
	if _, err := r.P.DB.Exec(`UPDATE challenge_environment SET state='queued',lease_id='',lease_until_ms=0,updated_ms=?
 WHERE challenge_id=? AND version=? AND state IN ('starting','ready')`, now, challengeID, version); err != nil {
		return "", err
	}
	if err := r.P.Emit("challenge_environment_released", challengeID, "", reason); err != nil {
		return "", err
	}
	l := envLease{ID: leaseID, ChallengeID: challengeID, Version: version, State: "releasing", CreatedMS: now}
	if err := r.enqueueEnvironmentRelease(server, l, challengeName, externalID, reason, true); err != nil {
		return "", err
	}
	return leaseID, nil
}

// notifyEnvironmentDecision batches a changed automatic resource board into a
// single Main control input. A higher-priority Ready request can therefore be
// seen immediately without asking Main to poll.
func (r *Engine) notifyEnvironmentDecision(server string, canAllocate bool) error {
	var queued, ready, maxUpdated, occupied, maxEnv int64
	if err := r.P.DB.QueryRow(`SELECT
 (SELECT count(*) FROM challenge_environment e JOIN challenges c ON c.id=e.challenge_id AND c.version=e.version
   WHERE e.state='queued' AND c.source=? AND c.external_id<>''),
 (SELECT coalesce(sum(e.ready),0) FROM challenge_environment e JOIN challenges c ON c.id=e.challenge_id AND c.version=e.version
   WHERE e.state='queued' AND c.source=? AND c.external_id<>''),
 (SELECT coalesce(max(e.updated_ms),0) FROM challenge_environment e JOIN challenges c ON c.id=e.challenge_id AND c.version=e.version
   WHERE e.state='queued' AND c.source=? AND c.external_id<>''),
 (SELECT count(*) FROM environment_leases WHERE state IN ('active','releasing')),
 (SELECT max_environments FROM environment_policy WHERE id=1)`, server, server, server).Scan(&queued, &ready, &maxUpdated, &occupied, &maxEnv); err != nil {
		return err
	}
	available := maxEnv - occupied
	if available < 0 {
		available = 0
	}
	// A full board is not actionable. Repeated queued/timestamp changes used
	// to wake Main only for it to rediscover that no slot could be allocated.
	// Host-side expiry, release cleanup, or an explicit release will make a
	// slot available and enqueue the single review below.
	if queued == 0 || !canAllocate || maxEnv <= 0 || available <= 0 {
		_, err := r.P.DB.Exec(`UPDATE environment_review_state SET signature='',updated_ms=?
 WHERE id=1 AND signature<>''`, time.Now().UnixMilli())
		return err
	}
	// maxUpdated changes during ordinary bookkeeping and is not by itself an
	// actionable resource-board event.
	signature := fmt.Sprintf("%s:%d:%d:%d:%d", server, queued, ready, occupied, maxEnv)
	sum := sha256.Sum256([]byte(signature))
	key := fmt.Sprintf("auto:env-review:%x", sum[:8])
	var previous string
	_ = r.P.DB.QueryRow(`SELECT signature FROM environment_review_state WHERE id=1`).Scan(&previous)
	if previous == signature {
		return nil
	}
	// Collapse a burst of board changes into one pending review. The signature
	// is only stored when a review is actually enqueued, so changes observed
	// while one is queued/running are picked up again after it finishes.
	var pendingReview int
	if err := r.P.DB.QueryRow(`SELECT count(*) FROM turns
 WHERE request_key LIKE 'auto:env-review:%' AND status IN ('queued','running')`).Scan(&pendingReview); err != nil {
		return err
	}
	if pendingReview > 0 {
		return nil
	}
	main, err := r.P.Session(r.P.Info.MainID)
	if err != nil {
		return err
	}
	msg := fmt.Sprintf("[容器资源板更新]\n当前有 %d 个空闲容器名额，%d 个待分配请求（其中 %d 个 ready）。请先调用 container_board 查看完整事实，再由你调用 container_allocate 或 container_release 作决定。不要按预计时长选题；Ready 请求优先于普通 Explore 请求。只有你已经授权或明确决定后才分配名额。", available, queued, ready)
	if _, err := r.enqueuePriority(main, msg, key, 70); err != nil {
		return err
	}
	_, err = r.P.DB.Exec(`INSERT INTO environment_review_state(id,signature,updated_ms) VALUES(1,?,?)
 ON CONFLICT(id) DO UPDATE SET signature=excluded.signature,updated_ms=excluded.updated_ms`, signature, time.Now().UnixMilli())
	return err
}
