package runtime

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/google/uuid"
)

type EnvironmentState struct {
	ChallengeID   string `json:"challenge_id"`
	Version       int    `json:"version"`
	Expected      bool   `json:"expected"`
	State         string `json:"state"`
	Reason        string `json:"reason,omitempty"`
	Detail        string `json:"detail,omitempty"`
	StaticSummary string `json:"static_summary,omitempty"`
	Required      string `json:"required_access,omitempty"`
	RequestedBy   string `json:"requested_by,omitempty"`
	Priority      int    `json:"priority,omitempty"`
	Ready         bool   `json:"ready,omitempty"`
	LeaseID       string `json:"lease_id,omitempty"`
	LeaseUntilMS  int64  `json:"lease_until_ms,omitempty"`
	UpdatedMS     int64  `json:"updated_ms,omitempty"`
}

func (r *Engine) readEnvironment(challengeID string, version int) (EnvironmentState, error) {
	var e EnvironmentState
	var expected int
	err := r.P.DB.QueryRow(`SELECT challenge_id,version,expected,state,reason,detail,static_summary,required_access,requested_by,priority,ready,lease_id,lease_until_ms,updated_ms
 FROM challenge_environment WHERE challenge_id=? AND version=?`, challengeID, version).
		Scan(&e.ChallengeID, &e.Version, &expected, &e.State, &e.Reason, &e.Detail, &e.StaticSummary, &e.Required, &e.RequestedBy, &e.Priority, &e.Ready, &e.LeaseID, &e.LeaseUntilMS, &e.UpdatedMS)
	e.Expected = expected != 0
	return e, err
}

func (r *Engine) difficultyFor(challengeID string) string {
	var d string
	if err := r.P.DB.QueryRow(`SELECT difficulty FROM challenge_meta WHERE challenge_id=?`, challengeID).Scan(&d); err == nil && strings.TrimSpace(d) != "" {
		return strings.TrimSpace(d)
	}
	return ""
}

func environmentPriority(difficulty string) int {
	d := strings.ToLower(strings.TrimSpace(difficulty))
	switch d {
	case "easy", "beginner", "simple", "低", "简单", "入门":
		return 1
	case "hard", "insane", "expert", "高", "困难", "难":
		return 3
	default:
		return 2
	}
}

func (r *Engine) requestEnvironmentTool(s project.Session) tool.CoreTool {
	return spec("request_environment",
		"需要容器继续工作时调用。手动项目会请求用户提供连接信息或授权；自动项目进入 Main 资源板等待分配。只有已有可立即使用的具体准备结果时才传 ready=true；普通探索请求省略。其余说明均为可选的简短补充，不要为了填表等待。",
		[]field{
			{name: "reason", optional: true, description: "可选：为什么现在需要环境。"},
			{name: "static_summary", optional: true, description: "可选：已完成的关键静态工作。"},
			{name: "required_access", optional: true, description: "可选：需要的访问或资源能力。"},
			func() field {
				f := choice("ready", "true", "false")
				f.optional = true
				return f
			}(),
		}, func(a args) (any, error) {
			return r.RequestEnvironmentReady(s.ID, a["reason"], a["static_summary"], a["required_access"], a["ready"] == "true")
		})
}

func limitText(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	rs := []rune(s)
	if len(rs) > max {
		rs = rs[:max]
	}
	return string(rs) + "…"
}

func (r *Engine) RequestEnvironment(sessionID, reason, staticSummary, requiredAccess string) (map[string]any, error) {
	return r.RequestEnvironmentReady(sessionID, reason, staticSummary, requiredAccess, false)
}

func (r *Engine) RequestEnvironmentReady(sessionID, reason, staticSummary, requiredAccess string, ready bool) (map[string]any, error) {
	if controller, ok := r.app.(EnvironmentController); ok {
		return controller.RequestEnvironment(r, sessionID, reason, staticSummary, requiredAccess, ready)
	}
	return r.requestEnvironment(sessionID, reason, staticSummary, requiredAccess, r.P.Info.Mode == "auto", ready)
}

func (r *Engine) RequestEnvironmentAsUser(sessionID, reason, staticSummary, requiredAccess string) (map[string]any, error) {
	return r.requestEnvironment(sessionID, reason, staticSummary, requiredAccess, false, false)
}

func (r *Engine) RequestEnvironmentAsAutomatic(sessionID, reason, staticSummary, requiredAccess string, ready bool) (map[string]any, error) {
	return r.requestEnvironment(sessionID, reason, staticSummary, requiredAccess, true, ready)
}

func (r *Engine) requestEnvironment(sessionID, reason, staticSummary, requiredAccess string, automatic, ready bool) (map[string]any, error) {
	s, err := r.P.Session(sessionID)
	if err != nil {
		return nil, err
	}
	if s.ChallengeID == "" || (s.Role != "triage" && s.Role != "command" && s.Role != "solver") {
		return nil, errors.New("只有题内解题角色可以请求环境")
	}
	c, err := r.P.Challenge(s.ChallengeID)
	if err != nil {
		return nil, err
	}
	if c.Version != s.Version {
		return nil, errors.New("题目已换版，请先刷新材料再请求环境")
	}
	state, err := r.control(c.ID)
	if err != nil {
		return nil, err
	}
	if state.Verdict == "ACCEPTED" || state.Reason == "complete" || state.Reason == "stopped" || state.Paused {
		return nil, errors.New("题目当前不可请求环境")
	}
	if slot, e := r.P.EnvironmentSlot(c.ID, "primary"); e == nil && slot.State == "ready" {
		if rawErr := r.markEnvironmentReady(c, project.Input{Environment: []byte(slot.Connection)}, ""); rawErr != nil {
			return nil, rawErr
		}
		return map[string]any{"challenge_id": c.ID, "version": c.Version, "status": "ready",
			"slot": slot.Slot, "slot_revision": slot.Revision}, nil
	}
	reason, staticSummary, requiredAccess = limitText(reason, 2000), limitText(staticSummary, 8000), limitText(requiredAccess, 2000)
	if reason == "" {
		reason = "静态分析完成，必须连接远端环境继续"
	}
	existing, err := r.readEnvironment(c.ID, c.Version)
	hadOpen := err == nil && (existing.State == "awaiting_user" || existing.State == "queued" || existing.State == "starting")
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if hadOpen {
		if existing.State == "awaiting_user" && !automatic {
			_, e := r.P.DB.Exec(`UPDATE challenge_environment SET reason=?,detail=?,static_summary=?,required_access=?,requested_by=?,updated_ms=?
 WHERE challenge_id=? AND version=?`, reason, requiredAccess, staticSummary, requiredAccess, s.ID, time.Now().UnixMilli(), c.ID, c.Version)
			if e != nil {
				return nil, e
			}
		}
		if automatic && ready && !existing.Ready &&
			(existing.State == "queued" || existing.State == "starting" || existing.State == "ready") {
			if _, e := r.P.DB.Exec(`UPDATE challenge_environment SET ready=1,updated_ms=? WHERE challenge_id=? AND version=? AND state IN ('queued','starting','ready')`,
				time.Now().UnixMilli(), c.ID, c.Version); e != nil {
				return nil, e
			}
		}
		return map[string]any{"challenge_id": c.ID, "version": c.Version, "status": existing.State, "duplicate": true}, nil
	}
	now := time.Now().UnixMilli()
	readyInt := 0
	if ready {
		readyInt = 1
	}
	if !automatic {
		if _, err = r.P.DB.Exec(`INSERT INTO challenge_environment
 (challenge_id,version,expected,state,reason,detail,static_summary,required_access,requested_by,priority,updated_ms)
 VALUES(?,?,1,'awaiting_user',?,?,?,?,?,2,?)
 ON CONFLICT(challenge_id,version) DO UPDATE SET expected=1,state='awaiting_user',reason=excluded.reason,detail=excluded.detail,
  static_summary=excluded.static_summary,required_access=excluded.required_access,requested_by=excluded.requested_by,
  lease_id='',lease_until_ms=0,not_before_ms=0,updated_ms=excluded.updated_ms`,
			c.ID, c.Version, reason, requiredAccess, staticSummary, requiredAccess, s.ID, now); err != nil {
			return nil, err
		}
		if err = r.P.Emit("challenge_environment_waiting_user", c.ID, s.ID, reason); err != nil {
			return nil, err
		}
		msg := fmt.Sprintf("[容器请求 %s v%d]\n题目 %s（本地编号 %s）的成员 %s 已完成静态分析，确认必须使用容器/远端靶机。\n必须使用环境的原因：%s\n已完成静态工作：%s\n需要的访问/资源：%s\n请 Main 在手动项目中向用户说明情况并询问连接信息或启动授权。未经用户明确给出连接信息/授权，不要自行启动容器。用户提供后，调用 provide_environment(challenge_id=%q, environment=\"用户提供的连接信息\") 更新 primary 环境槽位；这不是材料换版，也不会新建 Command，原等待会话会继续。",
			c.Name, c.Version, c.Name, c.ID, s.ID, reason, valueOrNone(staticSummary), valueOrNone(requiredAccess), c.ID)
		if _, err = r.enqueueMainUrgent("env", msg); err != nil {
			return nil, err
		}
		return map[string]any{"challenge_id": c.ID, "version": c.Version, "status": "awaiting_user"}, nil
	}
	priority := environmentPriority(r.difficultyFor(c.ID))
	if _, err = r.P.DB.Exec(`INSERT INTO challenge_environment
 (challenge_id,version,expected,state,reason,detail,static_summary,required_access,requested_by,priority,ready,updated_ms)
 VALUES(?,?,1,'queued',?,?,?,?,?,?,?,?)
 ON CONFLICT(challenge_id,version) DO UPDATE SET expected=1,state='queued',reason=excluded.reason,detail=excluded.detail,
  static_summary=excluded.static_summary,required_access=excluded.required_access,requested_by=excluded.requested_by,
  priority=excluded.priority,ready=max(challenge_environment.ready,excluded.ready),lease_id='',lease_until_ms=0,not_before_ms=0,updated_ms=excluded.updated_ms`,
		c.ID, c.Version, reason, requiredAccess, staticSummary, requiredAccess, s.ID, priority, readyInt, now); err != nil {
		return nil, err
	}
	if err = r.P.Emit("challenge_environment_queued", c.ID, s.ID, reason); err != nil {
		return nil, err
	}
	if gate := r.admissionGate(); gate != nil {
		if w, ok := gate.(interface{ Wake() }); ok {
			w.Wake()
		}
	}
	return map[string]any{"challenge_id": c.ID, "version": c.Version, "status": "queued", "priority": priority}, nil
}

func (r *Engine) provideEnvironmentTool() tool.CoreTool {
	return spec("provide_environment",
		"手动项目专属且只在真实用户直聊回合提供：用户在对话中明确给出容器地址、连接信息或启动授权后，把 env 原文写入该题的 primary 环境槽位并恢复等待会话。环境更新不会生成新的材料版本，也不会新建 Command；不要自行编造环境或替用户启动。",
		fields("challenge_id", "environment"), func(a args) (any, error) {
			return r.ProvideEnvironment(a["challenge_id"], a["environment"])
		})
}

func (r *Engine) ProvideEnvironment(challengeID, environmentText string) (map[string]any, error) {
	challengeID, environmentText = strings.TrimSpace(challengeID), strings.TrimSpace(environmentText)
	if challengeID == "" || environmentText == "" {
		return nil, errors.New("challenge_id 和 environment 不能为空")
	}
	if len(environmentText) > 256<<10 {
		return nil, errors.New("environment 内容过长")
	}
	trimmed := strings.TrimSpace(environmentText)
	var raw json.RawMessage
	if strings.HasPrefix(trimmed, "{") && json.Valid([]byte(trimmed)) {
		raw = json.RawMessage(trimmed)
	} else {
		var err error
		raw, err = json.Marshal(map[string]string{"details": environmentText})
		if err != nil {
			return nil, err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	c, err := r.P.Challenge(challengeID)
	if err != nil {
		return nil, err
	}
	state, err := r.control(c.ID)
	if err != nil {
		return nil, err
	}
	if state.Verdict == "ACCEPTED" || state.Reason == "complete" || state.Reason == "stopped" {
		return nil, errors.New("题目已结束，不能写入环境")
	}
	slot, changed, err := r.P.SetEnvironmentSlot(c.ID, "primary", "ready", "provided", string(raw), "", "main")
	if err != nil {
		return nil, err
	}
	if err = r.markEnvironmentReady(c, project.Input{Environment: raw}, ""); err != nil {
		return nil, err
	}
	resumed, err := r.resumeEnvironmentSlot(c, slot)
	if err != nil {
		return nil, err
	}
	r.signal()
	return map[string]any{
		"challenge_id": c.ID, "version": c.Version,
		"status": "ready", "slot": slot.Slot, "slot_revision": slot.Revision,
		"changed": changed, "resumed_session_id": resumed,
	}, nil
}

// markEnvironmentReady promotes an imported environment to the current
// revision's ready environment and extends the lease to its normal TTL.
func (r *Engine) markEnvironmentReady(c project.Challenge, in project.Input, leaseID string) error {
	if len(in.Environment) == 0 {
		return nil
	}
	var previous EnvironmentState
	_ = r.P.DB.QueryRow(`SELECT challenge_id,version,expected,state,reason,detail,static_summary,required_access,requested_by,priority,lease_id,lease_until_ms,updated_ms
 FROM challenge_environment WHERE challenge_id=? ORDER BY version DESC,updated_ms DESC LIMIT 1`, c.ID).
		Scan(&previous.ChallengeID, &previous.Version, new(int), &previous.State, &previous.Reason, &previous.Detail, &previous.StaticSummary, &previous.Required, &previous.RequestedBy, &previous.Priority, &previous.LeaseID, &previous.LeaseUntilMS, &previous.UpdatedMS)
	now := time.Now().UnixMilli()
	env, err := r.readEnvironment(c.ID, c.Version)
	if err == nil && env.State == "ready" {
		return nil
	}
	if leaseID == "" {
		leaseID = previous.LeaseID
	}
	requestedBy := previous.RequestedBy
	priority := previous.Priority
	if priority == 0 {
		priority = 2
	}
	reason, detail := previous.Reason, previous.Detail
	staticSummary, required := previous.StaticSummary, previous.Required
	if reason == "" && previous.Version == 0 {
		reason = "已提供环境"
	}
	until := int64(0)
	if leaseID != "" {
		var leaseMS int64
		_ = r.P.DB.QueryRow(`SELECT lease_ms FROM environment_policy WHERE id=1`).Scan(&leaseMS)
		var leaseRound int
		var leaseBudget, leaseExtension int64
		leaseErr := r.P.DB.QueryRow(`SELECT round,budget_ms,extension_ms
 FROM environment_leases WHERE id=? AND state='active'`, leaseID).Scan(&leaseRound, &leaseBudget, &leaseExtension)
		if leaseErr == nil && leaseRound > 0 {
			maxEnv, _, firstRoundMS, policyErr := r.environmentPolicySettings()
			if policyErr != nil {
				return policyErr
			}
			if leaseRound == 2 {
				leaseBudget, policyErr = r.secondRoundBudgetLocked(c.Source, now, firstRoundMS, maxEnv)
				if policyErr != nil {
					return policyErr
				}
			}
			if leaseBudget > 0 {
				until = now + leaseBudget + leaseExtension
				until = r.clampLeaseDeadlineLocked(until)
			}
			_, _ = r.P.DB.Exec(`UPDATE environment_leases
 SET lease_until_ms=?,version=?,budget_ms=?,lease_ready=1
 WHERE id=? AND state='active'`, until, c.Version, leaseBudget, leaseID)
		} else if leaseMS > 0 {
			until = now + leaseMS
			_, _ = r.P.DB.Exec(`UPDATE environment_leases SET lease_until_ms=?,version=? WHERE id=? AND state='active'`, until, c.Version, leaseID)
		}
	}
	if _, err = r.P.DB.Exec(`INSERT INTO challenge_environment
 (challenge_id,version,expected,state,reason,detail,static_summary,required_access,requested_by,priority,lease_id,lease_until_ms,updated_ms)
 VALUES(?,?,1,'ready',?,?,?,?,?,?,?,?,?)
 ON CONFLICT(challenge_id,version) DO UPDATE SET expected=1,state='ready',reason=excluded.reason,detail=excluded.detail,
  static_summary=excluded.static_summary,required_access=excluded.required_access,requested_by=excluded.requested_by,
  priority=excluded.priority,lease_id=excluded.lease_id,lease_until_ms=excluded.lease_until_ms,not_before_ms=0,updated_ms=excluded.updated_ms`,
		c.ID, c.Version, reason, detail, staticSummary, required, requestedBy, priority, leaseID, until, now); err != nil {
		return err
	}
	return r.P.Emit("challenge_environment_ready", c.ID, requestedBy, leaseID)
}

func (r *Engine) environmentStartFailedTool(server string) tool.CoreTool {
	return spec("environment_start_failed",
		"仅在收到宿主环境调度消息后使用：当真实平台工具明确显示环境配额仍被占用或启动失败时，报告 external_id 和真实原因。调度器会释放本租约并安排重试；不要自行换题或重复启动。",
		fields("external_id", "reason"), func(a args) (any, error) {
			return r.EnvironmentStartFailed(server, a["external_id"], a["reason"])
		})
}

func (r *Engine) EnvironmentStartFailed(server, externalID, reason string) (map[string]any, error) {
	server, externalID, reason = strings.TrimSpace(server), strings.TrimSpace(externalID), limitText(reason, 1000)
	if server == "" || externalID == "" {
		return nil, errors.New("external_id 不能为空")
	}
	if reason == "" {
		reason = "平台环境暂不可用"
	}
	var c project.Challenge
	err := r.P.DB.QueryRow(`SELECT id,name,folder,source,external_id,category,version,digest FROM challenges WHERE source=? AND external_id=?`, server, externalID).
		Scan(&c.ID, &c.Name, new(string), &c.Source, &c.ExternalID, &c.Category, &c.Version, new(string))
	if err != nil {
		return nil, errors.New("未找到该平台题目")
	}
	now := time.Now().UnixMilli()
	tx, err := r.P.DB.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE environment_leases SET state='released',released_ms=?
 WHERE challenge_id=? AND state IN ('active','releasing')`, now, c.ID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, errors.New("该题当前没有活动环境租约")
	}
	// Keep it queued for a later retry after a short cooldown. The exact
	// platform failure text is preserved for Main and the TUI.
	if _, err = tx.Exec(`UPDATE challenge_environment SET state='queued',lease_id='',lease_until_ms=0,
 not_before_ms=?,detail=?,updated_ms=? WHERE challenge_id=? AND version=?`,
		now+30_000, reason, now, c.ID, c.Version); err != nil {
		return nil, err
	}
	if err = emitTx(tx, "challenge_environment_start_failed", c.ID, "", reason); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return map[string]any{"challenge_id": c.ID, "status": "queued", "retry_after_ms": 30_000, "reason": reason}, nil
}

func (r *Engine) environmentReadyTool(server string) tool.CoreTool {
	return spec("environment_ready",
		"仅在收到宿主环境调度消息后使用：若已用 challenge_from_observation 在同一 external_id 登记 environment，可确认 primary 环境槽位是否就绪。槽位尚未写入时返回 pending，不要伪造 ready。",
		fields("external_id"), func(a args) (any, error) {
			return r.EnvironmentReady(server, a["external_id"])
		})
}

func (r *Engine) EnvironmentReady(server, externalID string) (map[string]any, error) {
	server, externalID = strings.TrimSpace(server), strings.TrimSpace(externalID)
	var c project.Challenge
	err := r.P.DB.QueryRow(`SELECT id,name,folder,source,external_id,category,version,digest FROM challenges WHERE source=? AND external_id=?`, server, externalID).
		Scan(&c.ID, &c.Name, new(string), &c.Source, &c.ExternalID, &c.Category, &c.Version, new(string))
	if err != nil {
		return nil, errors.New("未找到该平台题目")
	}
	slot, err := r.P.EnvironmentSlot(c.ID, "primary")
	if errors.Is(err, sql.ErrNoRows) {
		return map[string]any{"challenge_id": c.ID, "status": "pending", "message": "primary 环境槽位尚未写入；请先用 challenge_from_observation 登记真实返回的环境信息。"}, nil
	}
	if err != nil {
		return nil, err
	}
	if slot.State != "ready" {
		return map[string]any{"challenge_id": c.ID, "status": slot.State, "slot_revision": slot.Revision}, nil
	}
	if err = r.markEnvironmentReady(c, project.Input{Environment: []byte(slot.Connection)}, ""); err != nil {
		return nil, err
	}
	return map[string]any{"challenge_id": c.ID, "version": c.Version, "status": "ready",
		"slot": slot.Slot, "slot_revision": slot.Revision}, nil
}

// emitTx is the runtime counterpart of project.emit for the few environment
// transitions that update a lease and an event atomically.
func emitTx(tx *sql.Tx, kind, challengeID, sessionID, detail string) error {
	_, err := tx.Exec(`INSERT INTO events(created_ms,kind,challenge_id,session_id,detail) VALUES(?,?,?,?,?)`,
		time.Now().UnixMilli(), kind, challengeID, sessionID, detail)
	return err
}

// NewEnvironmentRequestID is exposed for tests and callers that need a
// stable request identifier before inserting a manual environment row.
func NewEnvironmentRequestID() string { return uuid.NewString() }
