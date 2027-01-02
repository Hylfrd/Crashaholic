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

// EnvironmentBoard is the compact fact set Main uses to allocate automatic
// project environments. It intentionally contains no duration or difficulty
// prediction.
func (r *Engine) EnvironmentBoard(server string) (map[string]any, error) {
	server = strings.TrimSpace(server)
	if server == "" {
		return nil, errors.New("当前项目没有绑定平台")
	}
	var maxEnv, leaseMS int64
	if err := r.P.DB.QueryRow(`SELECT max_environments,lease_ms FROM environment_policy WHERE id=1`).Scan(&maxEnv, &leaseMS); err != nil {
		return nil, err
	}
	rows, err := r.P.DB.Query(`SELECT l.id,l.challenge_id,coalesce(c.external_id,''),coalesce(c.name,''),l.version,l.state,
 coalesce(e.state,''),coalesce(e.ready,0),coalesce(e.reason,''),l.lease_until_ms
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
		var version, ready int
		var until int64
		if err := rows.Scan(&leaseID, &challengeID, &externalID, &name, &version, &leaseState, &envState, &ready, &reason, &until); err != nil {
			rows.Close()
			return nil, err
		}
		used++
		occupied = append(occupied, map[string]any{
			"lease_id": leaseID, "challenge_id": challengeID, "external_id": externalID,
			"name": name, "version": version, "lease_state": leaseState,
			"environment_state": envState, "ready": ready != 0,
			"reason": reason, "lease_until_ms": until, "health": "unverified",
		})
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
		"health_note": "health 未经独立探测时为 unverified，不能把槽位 ready 当作服务健康证明",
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
	var maxEnv, leaseMS int64
	if err := r.P.DB.QueryRow(`SELECT max_environments,lease_ms FROM environment_policy WHERE id=1`).Scan(&maxEnv, &leaseMS); err != nil {
		return 0, 0, err
	}
	return maxEnv, leaseMS, nil
}

// EnvironmentPolicy returns the explicit automatic-project container policy.
// Zero capacity means Main has not configured capacity yet; zero lease means
// no time-based expiry (Main/runtime release still applies).
func (r *Engine) EnvironmentPolicy() (maxEnvironments, leaseMS int64, err error) {
	return r.environmentPolicy()
}

func (r *Engine) ConfigureEnvironmentPolicy(maxEnvironments, leaseMS int64) error {
	if maxEnvironments < 0 || leaseMS < 0 {
		return errors.New("容器容量和租约时间不能为负数")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	_, err := r.P.DB.Exec(`UPDATE environment_policy SET max_environments=?,lease_ms=?,updated_ms=? WHERE id=1`,
		maxEnvironments, leaseMS, time.Now().UnixMilli())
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
	maxEnv, leaseMS, err := r.environmentPolicy()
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
	startDeadline := int64(0)
	if leaseMS > 0 {
		startDeadline = now + 5*60*1000
		if leaseMS < 5*60*1000 {
			startDeadline = now + leaseMS
		}
	}
	if _, err := r.P.DB.Exec(`INSERT INTO environment_leases(id,challenge_id,version,lease_until_ms,created_ms,state)
 VALUES(?,?,?,?,?,'active')`, leaseID, challengeID, version, startDeadline, now); err != nil {
		return "", 0, err
	}
	if _, err := r.P.DB.Exec(`UPDATE challenge_environment SET state='starting',lease_id=?,lease_until_ms=?,updated_ms=?
 WHERE challenge_id=? AND version=? AND state='queued'`, leaseID, startDeadline, now, challengeID, version); err != nil {
		return "", 0, err
	}
	if err := r.P.Emit("challenge_environment_starting", challengeID, "", leaseID); err != nil {
		return "", 0, err
	}
	msg := fmt.Sprintf("[环境调度租约 %s]\nMain 已把环境名额分配给题目 %s（external_id=%s，本地编号 %s，v%d）。\n请使用本轮真实可用的平台工具，只为这道题启动/获取容器环境；读取实际返回，成功后按同一 external_id 用 challenge_from_observation 登记 environment。Engine 只更新 primary 环境槽位，不改变材料版本。\n若平台明确显示配额仍满或环境暂时无法启动，调用 environment_start_failed(external_id=%q, reason=\"真实原因\")。不要自行换题、不要为其他题启动环境、不要重复启动同一租约。",
		leaseID, name, externalID, challengeID, version, externalID)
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
	if queued == 0 || !canAllocate {
		return nil
	}
	signature := fmt.Sprintf("%s:%d:%d:%d:%d:%d:%t", server, queued, ready, maxUpdated, occupied, maxEnv, int64(maxEnv)-occupied > 0)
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
	msg := "[容器资源板更新]\n自动环境请求已变化或出现空闲名额。请先调用 container_board 查看完整事实，再由你调用 container_allocate 或 container_release 作决定。不要按预计时长选题；Ready 请求优先于普通 Explore 请求。只有你已经授权或明确决定后才分配名额。"
	if _, err := r.enqueuePriority(main, msg, key, 70); err != nil {
		return err
	}
	_, err = r.P.DB.Exec(`INSERT INTO environment_review_state(id,signature,updated_ms) VALUES(1,?,?)
 ON CONFLICT(id) DO UPDATE SET signature=excluded.signature,updated_ms=excluded.updated_ms`, signature, time.Now().UnixMilli())
	return err
}
