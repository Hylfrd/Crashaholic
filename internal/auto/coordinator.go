package auto

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/runtime"
	"github.com/google/uuid"
)

const (
	maxBatchSize = 3

	retryCooldown1 = 15 * time.Second
	retryCooldown2 = time.Minute
	retryCooldown3 = 5 * time.Minute
)

type Status struct {
	State               string `json:"state"`
	Server              string `json:"server,omitempty"`
	MaxActiveChallenges int    `json:"max_active_challenges"`
	ActiveChallenges    int    `json:"active_challenges"`
	ReservedChallenges  int    `json:"reserved_challenges"`
	BacklogChallenges   int    `json:"backlog_challenges"`
	WaitingEnvironment  int    `json:"waiting_environment"`
	QueuedEnvironments  int    `json:"queued_environments,omitempty"`
	AwaitingEnvironment int    `json:"awaiting_user_environments,omitempty"`
	LastEventMS         int64  `json:"last_event_ms,omitempty"`
	EventsConsumed      int    `json:"events_consumed"`
	LastError           string `json:"last_error,omitempty"`
}

// Coordinator owns automatic intake policy only. It never discovers or calls
// upstream MCP tools; Runtime's canonical event stream is its sole source.
type Coordinator struct {
	r *runtime.Engine
	p *project.Project

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	wake   chan struct{}

	mu      sync.Mutex
	status  Status
	closed  bool
	started bool
	active  map[string]bool
	server  string

	gateMu sync.Mutex
}

func New(parent context.Context, r *runtime.Engine) (*Coordinator, error) {
	if r == nil || r.P == nil {
		return nil, errors.New("automatic coordinator requires a runtime project")
	}
	if r.P.Info.Mode != "auto" {
		return nil, errors.New("automatic coordinator is only available for automatic projects")
	}
	if err := ensureStore(r.P.DB); err != nil {
		return nil, err
	}
	policy, err := readPolicy(r.P.DB)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	c := &Coordinator{
		r: r, p: r.P, ctx: ctx, cancel: cancel, wake: make(chan struct{}, 1),
		status: Status{State: "inactive", MaxActiveChallenges: policy.MaxActiveChallenges},
	}
	r.SetAutoAdmissionGate(c)
	return c, nil
}

func (c *Coordinator) Start() {
	c.mu.Lock()
	if c.started || c.closed {
		c.mu.Unlock()
		return
	}
	c.started = true
	c.mu.Unlock()
	c.wg.Add(1)
	go c.loop()
	c.Wake()
}

func (c *Coordinator) Close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	started := c.started
	c.mu.Unlock()
	c.r.SetAutoAdmissionGate(nil)
	c.cancel()
	if started {
		c.wg.Wait()
	}
}

func (c *Coordinator) Wake() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *Coordinator) Policy() (Policy, error) {
	return readPolicy(c.p.DB)
}

func (c *Coordinator) SetMaxActive(maxActive int) (Policy, error) {
	policy, err := writePolicy(c.p.DB, maxActive)
	if err != nil {
		return Policy{}, err
	}
	if _, err := c.p.DB.Exec(`UPDATE auto_seen SET attempts=0,updated_ms=0 WHERE status='backlog'`); err != nil {
		return Policy{}, err
	}
	c.mu.Lock()
	c.status.MaxActiveChallenges = maxActive
	c.mu.Unlock()
	c.Wake()
	return policy, nil
}

func (c *Coordinator) Status() Status {
	policy, _ := readPolicy(c.p.DB)
	c.mu.Lock()
	out := c.status
	c.mu.Unlock()
	if policy.MaxActiveChallenges > 0 {
		out.MaxActiveChallenges = policy.MaxActiveChallenges
	}
	if snap, err := c.r.AutoWorkSnapshot(); err == nil {
		out.ActiveChallenges = snap.ActiveCount
		if snap.Server != "" {
			out.Server = snap.Server
		}
	}
	server := out.Server
	if server != "" {
		_ = c.p.DB.QueryRow(`SELECT
 (SELECT count(*) FROM auto_seen WHERE server=? AND status IN ('backlog','retry')),
 (SELECT count(*) FROM auto_seen s WHERE server=? AND s.status='reserved'
   AND NOT EXISTS(SELECT 1 FROM challenges c WHERE c.source=s.server AND c.external_id=s.external_id)),
 (SELECT count(*) FROM auto_seen WHERE server=? AND status='waiting_environment')`,
			server, server, server).Scan(&out.BacklogChallenges, &out.ReservedChallenges, &out.WaitingEnvironment)
		// Derive consumed counters from durable events so a status read that
		// races a just-committed consume tick never observes stale memory.
		var consumed int
		var lastEvent int64
		if err := c.p.DB.QueryRow(`SELECT count(*),coalesce(max(occurred_ms),0)
 FROM platform_events WHERE server=? AND route='auto_admit' AND processed_ms>0`, server).
			Scan(&consumed, &lastEvent); err == nil {
			out.EventsConsumed = consumed
			if lastEvent > out.LastEventMS {
				out.LastEventMS = lastEvent
			}
		}
	}
	// Environment state is owned by Runtime. Counts are advisory UI data and
	// must not fail status when an older project has not opened that schema yet.
	_ = c.p.DB.QueryRow(`SELECT
 coalesce(sum(state='queued'),0),coalesce(sum(state='awaiting_user'),0)
 FROM challenge_environment`).Scan(&out.QueuedEnvironments, &out.AwaitingEnvironment)
	return out
}

func (c *Coordinator) updateStatus(fn func(*Status)) {
	c.mu.Lock()
	fn(&c.status)
	c.mu.Unlock()
}

func (c *Coordinator) loop() {
	defer c.wg.Done()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-ticker.C:
		case <-c.wake:
		}
		if c.ctx.Err() != nil {
			return
		}
		c.step()
	}
}

func (c *Coordinator) step() {
	snapshot, err := c.r.AutoWorkSnapshot()
	if err != nil {
		c.setError("snapshot", err)
		return
	}
	// Runtime owns lease policy; the coordinator drives its scheduler on every
	// tick, including when the window is closed so active leases can be
	// released and requeued instead of leaking capacity.
	if scheduler, ok := any(c.r).(interface {
		ProcessEnvironments(runtime.AutoWorkSnapshot) error
	}); ok {
		if err := scheduler.ProcessEnvironments(snapshot); err != nil {
			c.setError("environments", err)
		}
	}
	if snapshot.Mode != "auto" || snapshot.Paused || !snapshot.InWindow || snapshot.Server == "" {
		c.updateStatus(func(s *Status) {
			s.State = "inactive"
			s.Server = snapshot.Server
			s.LastError = ""
		})
		return
	}
	released := c.noteActiveWork(snapshot.Server, snapshot.ActiveChallengeIDs)
	added, lastEvent, err := c.consumePlatformEvents(snapshot.Server)
	if err != nil {
		c.setError("events", err)
	} else {
		c.updateStatus(func(s *Status) {
			s.State = "watching"
			s.Server = snapshot.Server
			s.LastError = ""
			s.EventsConsumed += added
			if lastEvent > s.LastEventMS {
				s.LastEventMS = lastEvent
			}
		})
	}
	if err := c.reconcileVisibility(snapshot.Server); err != nil {
		c.setError("visibility", err)
	}
	if err := c.reconcileBatches(snapshot); err != nil {
		c.setError("reconcile", err)
	}
	if released {
		if err := c.resetBacklog(snapshot.Server, 0); err != nil {
			c.setError("backlog_reset", err)
		}
	}
	if err := c.admit(snapshot); err != nil {
		c.setError("admit", err)
	}
	var streamError string
	if err := c.p.DB.QueryRow("SELECT last_error FROM platform_sync WHERE server=?", snapshot.Server).Scan(&streamError); err == nil && streamError != "" {
		c.setError("stream", errors.New(streamError))
	}
}

// consumePlatformEvents translates the canonical event envelope into local
// backlog rows. It deliberately ignores event.Type so new event categories do
// not require Runtime changes when an adapter learns to emit them.
func (c *Coordinator) consumePlatformEvents(server string) (added int, lastEvent int64, err error) {
	rows, err := c.p.DB.Query(`SELECT event_id,payload FROM platform_events
 WHERE server=? AND route='auto_admit' AND processed_ms=0
 ORDER BY ingested_ms,event_id LIMIT 500`, server)
	if err != nil {
		return 0, 0, err
	}
	type pendingEvent struct {
		eventID string
		payload string
	}
	var events []pendingEvent
	for rows.Next() {
		var event pendingEvent
		if err := rows.Scan(&event.eventID, &event.payload); err != nil {
			rows.Close()
			return 0, 0, err
		}
		events = append(events, event)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil || len(events) == 0 {
		return 0, 0, err
	}
	now := time.Now().UnixMilli()
	tx, err := c.p.DB.Begin()
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	type discovered struct {
		eventID, externalID, name, difficulty string
	}
	var found []discovered
	for _, pending := range events {
		var event contest.PlatformEvent
		if json.Unmarshal([]byte(pending.payload), &event) == nil && event.Subject != nil {
			if id := strings.TrimSpace(event.Subject.ID); id != "" {
				difficulty := eventDifficulty(event.Data)
				res, insertErr := tx.Exec(`INSERT OR IGNORE INTO auto_seen(server,external_id,name,difficulty,status,first_seen_ms,updated_ms)
 VALUES(?,?,?,?,'backlog',?,?)`, server, id, event.Subject.Name, difficulty, now, now)
				if insertErr != nil {
					return 0, 0, insertErr
				}
				if n, _ := res.RowsAffected(); n > 0 {
					added++
				} else if _, updateErr := tx.Exec(`UPDATE auto_seen SET
 name=CASE WHEN ?<>'' THEN ? ELSE name END,
 difficulty=CASE WHEN ?<>'' THEN ? ELSE difficulty END,
 status=CASE WHEN status IN ('hidden','failed') THEN 'backlog' ELSE status END,
 attempts=CASE WHEN status IN ('hidden','failed','backlog') THEN 0 ELSE attempts END,
 updated_ms=CASE WHEN status IN ('hidden','failed','backlog') THEN 0 ELSE updated_ms END
 WHERE server=? AND external_id=?`,
					event.Subject.Name, event.Subject.Name, difficulty, difficulty, server, id); updateErr != nil {
					return 0, 0, updateErr
				}
				found = append(found, discovered{eventID: pending.eventID, externalID: id, name: event.Subject.Name, difficulty: difficulty})
			}
		}
		if event.OccurredAt.UnixMilli() > lastEvent {
			lastEvent = event.OccurredAt.UnixMilli()
		}
		if _, err := tx.Exec(`UPDATE platform_events SET processed_ms=? WHERE server=? AND event_id=?`,
			now, server, pending.eventID); err != nil {
			return 0, 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	// Record the visible skeleton only after releasing the single SQLite
	// connection used by the transaction. Runtime creates the display-only
	// placeholder; it never changes auto_seen state or capacity accounting.
	if recorder, ok := any(c.r).(interface {
		RecordSkeleton(server, externalID, name, difficulty string) error
	}); ok {
		for i, item := range found {
			if e := recorder.RecordSkeleton(server, item.externalID, item.name, item.difficulty); e != nil {
				// Re-open this and all later events so a transient Runtime
				// storage error cannot permanently lose their skeletons.
				for _, retry := range found[i:] {
					_, _ = c.p.DB.Exec(`UPDATE platform_events SET processed_ms=0 WHERE server=? AND event_id=?`, server, retry.eventID)
				}
				return added, lastEvent, e
			}
		}
	}
	return added, lastEvent, nil
}

// eventDifficulty extracts a platform-neutral difficulty hint from canonical
// event data. Missing or unrecognized values stay empty and are treated as
// medium priority by Runtime's environment scheduler.
func eventDifficulty(data map[string]any) string {
	if len(data) == 0 {
		return ""
	}
	raw, ok := data["difficulty"]
	if !ok {
		raw, ok = data["level"]
	}
	if !ok {
		return ""
	}
	return normalizeDifficulty(raw)
}

func normalizeDifficulty(raw any) string {
	switch v := raw.(type) {
	case string:
		return normalizeDifficultyText(v)
	case float64:
		return difficultyNumber(v)
	case float32:
		return difficultyNumber(float64(v))
	case int:
		return difficultyNumber(float64(v))
	case int64:
		return difficultyNumber(float64(v))
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return ""
		}
		return difficultyNumber(f)
	case map[string]any:
		for _, key := range []string{"name", "label", "value", "level"} {
			if inner, exists := v[key]; exists {
				if normalized := normalizeDifficulty(inner); normalized != "" {
					return normalized
				}
			}
		}
	}
	return ""
}

func difficultyNumber(v float64) string {
	if v <= 0 {
		return ""
	}
	switch {
	case v <= 1:
		return "easy"
	case v <= 2:
		return "medium"
	default:
		return "hard"
	}
}

func normalizeDifficultyText(text string) string {
	s := strings.ToLower(strings.TrimSpace(text))
	if s == "" {
		return ""
	}
	if n, err := strconv.ParseFloat(s, 64); err == nil {
		return difficultyNumber(n)
	}
	switch {
	case strings.Contains(s, "easy"), strings.Contains(s, "简单"), strings.Contains(s, "入门"), strings.Contains(s, "低"):
		return "easy"
	case strings.Contains(s, "hard"), strings.Contains(s, "困难"), strings.Contains(s, "高难"), strings.Contains(s, "难"):
		return "hard"
	case strings.Contains(s, "medium"), strings.Contains(s, "中等"), strings.Contains(s, "中"):
		return "medium"
	}
	return ""
}

// noteActiveWork resets deferred retry cooldowns when an active challenge
// finishes. A completed task may have released the platform resource that
// forced Main to defer the remaining candidates.
func (c *Coordinator) noteActiveWork(server string, ids []string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	current := make(map[string]bool, len(ids))
	for _, id := range ids {
		current[id] = true
	}
	released := false
	if c.server != "" && c.server != server {
		c.active = nil
	}
	for id := range c.active {
		if !current[id] {
			released = true
			break
		}
	}
	c.server = server
	c.active = current
	return released
}

func (c *Coordinator) resetBacklog(server string, updated int64) error {
	_, err := c.p.DB.Exec(`UPDATE auto_seen SET status='backlog',attempts=0,updated_ms=?
 WHERE (?='' OR server=?) AND status IN ('backlog','waiting_environment')`, updated, server, server)
	return err
}

// reconcileVisibility applies the latest canonical visibility signal for
// each platform challenge. Historical available events must not keep hidden
// challenges in the backlog, while a failure left by an older coordinator is
// recovered when the challenge is still visible.
func (c *Coordinator) reconcileVisibility(server string) error {
	rows, err := c.p.DB.Query(`SELECT p.challenge_external_id,p.route,p.type,
 coalesce(s.status,''),coalesce(s.attempts,0)
 FROM platform_events p
 JOIN (
   SELECT challenge_external_id,max(rowid) AS last_rowid
   FROM platform_events
   WHERE server=? AND challenge_external_id<>''
     AND (route='auto_admit' OR type='challenge.hidden')
   GROUP BY challenge_external_id
 ) last ON p.rowid=last.last_rowid
 LEFT JOIN auto_seen s ON s.server=? AND s.external_id=p.challenge_external_id`, server, server)
	if err != nil {
		return err
	}
	type change struct {
		id      string
		visible bool
	}
	var changes []change
	for rows.Next() {
		var id, route, kind, status string
		var attempts int
		if err := rows.Scan(&id, &route, &kind, &status, &attempts); err != nil {
			rows.Close()
			return err
		}
		if route == "auto_admit" {
			if status == "hidden" || status == "failed" {
				changes = append(changes, change{id: id, visible: true})
			}
		} else if kind == "challenge.hidden" && (status == "backlog" || status == "reserved" || status == "waiting_environment" || status == "failed") {
			changes = append(changes, change{id: id})
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil || len(changes) == 0 {
		return err
	}
	now := time.Now().UnixMilli()
	tx, err := c.p.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, item := range changes {
		if item.visible {
			if _, err := tx.Exec(`UPDATE auto_seen SET status='backlog',attempts=0,updated_ms=0
 WHERE server=? AND external_id=? AND status IN ('hidden','failed')
 AND NOT EXISTS(SELECT 1 FROM challenges WHERE source=? AND external_id=?)`,
				server, item.id, server, item.id); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.Exec(`UPDATE auto_seen SET status='hidden',attempts=0,updated_ms=?
 WHERE server=? AND external_id=? AND status IN ('backlog','reserved','waiting_environment','failed')
 AND NOT EXISTS(SELECT 1 FROM challenges WHERE source=? AND external_id=?)`,
			now, server, item.id, server, item.id); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM auto_reservation WHERE server=? AND external_id=?
 AND NOT EXISTS(SELECT 1 FROM challenges WHERE source=? AND external_id=?)`,
			server, item.id, server, item.id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (c *Coordinator) setError(where string, err error) {
	if err == nil {
		return
	}
	message := where + ": " + err.Error()
	if len(message) > 500 {
		message = message[:500]
	}
	c.updateStatus(func(s *Status) {
		s.State = "error"
		s.LastError = message
	})
}

func (c *Coordinator) admit(snapshot runtime.AutoWorkSnapshot) error {
	if snapshot.MainBusy || snapshot.AutoTurnsQueued > 0 || snapshot.AutoTurnsRunning > 0 {
		return nil
	}
	policy, err := readPolicy(c.p.DB)
	if err != nil {
		return err
	}
	reserved, err := c.reservedPending(snapshot.Server)
	if err != nil {
		return err
	}
	capacity := policy.MaxActiveChallenges - snapshot.ActiveCount - reserved
	if capacity <= 0 {
		return nil
	}
	limit := capacity
	if limit > maxBatchSize {
		limit = maxBatchSize
	}
	now := time.Now()
	rows, err := c.p.DB.Query(`SELECT external_id,name FROM auto_seen
 WHERE server=? AND status='backlog' AND (
 attempts=0 OR
 (attempts=1 AND updated_ms<=?) OR
 (attempts=2 AND updated_ms<=?) OR
 (attempts>=3 AND updated_ms<=?))
 ORDER BY first_seen_ms,external_id LIMIT ?`,
		snapshot.Server, now.Add(-retryCooldown1).UnixMilli(),
		now.Add(-retryCooldown2).UnixMilli(), now.Add(-retryCooldown3).UnixMilli(), limit)
	if err != nil {
		return err
	}
	var ids, names []string
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if len(ids) == 0 {
		return nil
	}
	batchID := uuid.NewString()
	requestKey := "auto:admit:" + batchID
	message := admissionMessage(batchID, ids, names)
	encoded, _ := json.Marshal(ids)
	nowMS := now.UnixMilli()
	tx, err := c.p.DB.Begin()
	if err != nil {
		return err
	}
	if _, err = tx.Exec(`INSERT INTO auto_batch(id,server,request_key,candidate_ids,message,status,created_ms,updated_ms)
 VALUES(?,?,?,?,?,'queued',?,?)`, batchID, snapshot.Server, requestKey, string(encoded), message, nowMS, nowMS); err != nil {
		tx.Rollback()
		return err
	}
	for _, id := range ids {
		if _, err = tx.Exec(`UPDATE auto_seen SET status='reserved',updated_ms=? WHERE server=? AND external_id=?`, nowMS, snapshot.Server, id); err != nil {
			tx.Rollback()
			return err
		}
		if _, err = tx.Exec(`INSERT OR IGNORE INTO auto_reservation(server,external_id,batch_id) VALUES(?,?,?)`, snapshot.Server, id, batchID); err != nil {
			tx.Rollback()
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	turnID, _, err := c.r.EnqueueAuto(requestKey, message)
	if err != nil {
		c.releaseBatch(batchID, "failed")
		return err
	}
	if turnID == 0 {
		_ = c.p.DB.QueryRow(`SELECT id FROM turns WHERE request_key=?`, requestKey).Scan(&turnID)
	}
	_, _ = c.p.DB.Exec(`UPDATE auto_batch SET turn_id=?,updated_ms=? WHERE id=?`, turnID, time.Now().UnixMilli(), batchID)
	return nil
}

func admissionMessage(batchID string, ids, names []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[自动接题批次 %s]\n统一事件流报告了 %d 道尚未登记的题目，已为本批次预留：\n", batchID, len(ids))
	for i, id := range ids {
		name := names[i]
		if name == "" {
			name = "未命名题目"
		}
		fmt.Fprintf(&b, "- external_id=%s，题名=%s\n", id, name)
	}
	b.WriteString("请只处理以上这些题：使用本轮实际暴露的只读平台操作读取题面，再用 challenge_from_observation 按真实 schema 尽早登记已可读取的题面/附件（environment 可先省略，有真实难度时填 difficulty），让 Triage 先静态分析。确认需要容器后由题内 request_environment 进入环境请求队列；先查看 container_board，再由 Main 用 container_allocate 明确分配名额，收到环境调度租约后使用本轮真实平台操作启动并补登记 environment，最后由 Main 决定保留、释放或转移。只有题面本身必须先启动环境才能读取时才在接题阶段请求；若配额已满或没有可用环境，可将候选项标记为等待环境并结束本轮，不要当作普通暂缓反复重试。不要扫描或登记列表中的其他题目，不要处理其他批次。")
	b.WriteString("若本地 source 只有文字而题面要求二进制、固件或其他样本，先把它视为“可能由平台容器提供”，让 Triage 用 request_environment 核对下载或文件入口；不要在没有检查平台能力前就要求用户补件。容器环境里的观察必须与同一 external_id 匹配，禁止跨题复用 environment observation。")
	return b.String()
}

type batchRow struct {
	ID         string
	Server     string
	RequestKey string
	IDsJSON    string
	Message    string
	Status     string
	TurnID     int64
}

func (c *Coordinator) reconcileBatches(snapshot runtime.AutoWorkSnapshot) error {
	rows, err := c.p.DB.Query(`SELECT id,server,request_key,candidate_ids,message,status,turn_id
 FROM auto_batch WHERE status IN ('queued','running','materializing') ORDER BY created_ms,id`)
	if err != nil {
		return err
	}
	var batches []batchRow
	for rows.Next() {
		var b batchRow
		if err := rows.Scan(&b.ID, &b.Server, &b.RequestKey, &b.IDsJSON, &b.Message, &b.Status, &b.TurnID); err != nil {
			rows.Close()
			return err
		}
		batches = append(batches, b)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, batch := range batches {
		var turnID int64
		var turnStatus string
		err := c.p.DB.QueryRow(`SELECT id,status FROM turns WHERE request_key=?`, batch.RequestKey).Scan(&turnID, &turnStatus)
		if errors.Is(err, sql.ErrNoRows) {
			id, _, enqueueErr := c.r.EnqueueAuto(batch.RequestKey, batch.Message)
			if enqueueErr != nil {
				return enqueueErr
			}
			if id != 0 {
				_, _ = c.p.DB.Exec(`UPDATE auto_batch SET turn_id=?,updated_ms=? WHERE id=?`, id, time.Now().UnixMilli(), batch.ID)
			}
			continue
		}
		if err != nil {
			return err
		}
		if turnStatus == "queued" || turnStatus == "running" {
			if batch.Status != turnStatus || batch.TurnID != turnID {
				_, _ = c.p.DB.Exec(`UPDATE auto_batch SET status=?,turn_id=?,updated_ms=? WHERE id=?`, turnStatus, turnID, time.Now().UnixMilli(), batch.ID)
			}
			continue
		}
		var ids []string
		if err := json.Unmarshal([]byte(batch.IDsJSON), &ids); err != nil {
			return err
		}
		tx, err := c.p.DB.Begin()
		if err != nil {
			return err
		}
		now := time.Now().UnixMilli()
		type candidateState struct {
			id       string
			exists   bool
			pending  bool
			status   string
			attempts int
		}
		states := make([]candidateState, 0, len(ids))
		waitingMaterial := false
		for _, externalID := range ids {
			state := candidateState{id: externalID}
			if err = tx.QueryRow(`SELECT status,attempts FROM auto_seen WHERE server=? AND external_id=?`,
				batch.Server, externalID).Scan(&state.status, &state.attempts); err != nil {
				tx.Rollback()
				return err
			}
			if err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM challenges WHERE source=? AND external_id=?)`,
				batch.Server, externalID).Scan(&state.exists); err != nil {
				tx.Rollback()
				return err
			}
			if !state.exists && state.status != "hidden" {
				if err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM material_batches WHERE server=? AND external_id=? AND status IN ('pending','running'))`,
					batch.Server, externalID).Scan(&state.pending); err != nil {
					tx.Rollback()
					return err
				}
				if state.pending {
					waitingMaterial = true
				}
			}
			states = append(states, state)
		}
		if waitingMaterial {
			if batch.Status != "materializing" {
				if _, err = tx.Exec(`UPDATE auto_batch SET status='materializing',turn_id=?,updated_ms=? WHERE id=?`, turnID, now, batch.ID); err != nil {
					tx.Rollback()
					return err
				}
			}
			if err = tx.Commit(); err != nil {
				return err
			}
			continue
		}
		missing := 0
		for _, state := range states {
			externalID := state.id
			if state.exists {
				if _, err = tx.Exec(`UPDATE auto_seen SET status='admitted',updated_ms=? WHERE server=? AND external_id=?`, now, batch.Server, externalID); err != nil {
					tx.Rollback()
					return err
				}
				continue
			}
			if state.status == "hidden" || state.status == "waiting_environment" {
				continue
			}
			missing++
			nextAttempts := state.attempts + 1
			if _, err = tx.Exec(`UPDATE auto_seen SET status='backlog',attempts=?,updated_ms=? WHERE server=? AND external_id=?`,
				nextAttempts, now, batch.Server, externalID); err != nil {
				tx.Rollback()
				return err
			}
		}
		if _, err = tx.Exec(`DELETE FROM auto_reservation WHERE batch_id=?`, batch.ID); err != nil {
			tx.Rollback()
			return err
		}
		batchStatus := "done"
		if missing > 0 {
			batchStatus = "released"
		}
		if _, err = tx.Exec(`UPDATE auto_batch SET status=?,updated_ms=? WHERE id=?`, batchStatus, now, batch.ID); err != nil {
			tx.Rollback()
			return err
		}
		if err = tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func (c *Coordinator) releaseBatch(batchID, status string) {
	tx, err := c.p.DB.Begin()
	if err != nil {
		return
	}
	defer tx.Rollback()
	_, _ = tx.Exec(`UPDATE auto_seen SET status='backlog',updated_ms=?
 WHERE status='reserved' AND EXISTS(SELECT 1 FROM auto_reservation r WHERE r.batch_id=? AND r.server=auto_seen.server AND r.external_id=auto_seen.external_id)`, time.Now().UnixMilli(), batchID)
	_, _ = tx.Exec(`DELETE FROM auto_reservation WHERE batch_id=?`, batchID)
	_, _ = tx.Exec(`UPDATE auto_batch SET status=?,updated_ms=? WHERE id=?`, status, time.Now().UnixMilli(), batchID)
	_ = tx.Commit()
}

func (c *Coordinator) reservedPending(server string) (int, error) {
	var count int
	err := c.p.DB.QueryRow(`SELECT count(*) FROM auto_seen s
 WHERE s.server=? AND s.status='reserved'
 AND NOT EXISTS(SELECT 1 FROM challenges c WHERE c.source=s.server AND c.external_id=s.external_id)`, server).Scan(&count)
	return count, err
}

func (c *Coordinator) AllowAutoAdmission(server, externalID, turnKey string) error {
	c.gateMu.Lock()
	defer c.gateMu.Unlock()
	// Registration turns also update the environment slot of a challenge that
	// was admitted earlier (auto:env:<lease>, auto:env-review:<hash>, ...).
	// Only a brand-new challenge needs an auto_batch reservation.
	var exists bool
	if err := c.p.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM challenges WHERE source=? AND external_id=?)`, server, externalID).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	var status string
	err := c.p.DB.QueryRow(`SELECT b.status FROM auto_batch b
 JOIN auto_reservation r ON r.batch_id=b.id AND r.server=b.server AND r.external_id=?
 WHERE b.request_key=? AND b.server=?`, externalID, turnKey, server).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("自动接题批次未预留题号 %s", externalID)
	}
	if err != nil {
		return err
	}
	if status != "queued" && status != "running" && status != "materializing" {
		return fmt.Errorf("自动接题批次已结束，不能登记题号 %s", externalID)
	}
	policy, err := readPolicy(c.p.DB)
	if err != nil {
		return err
	}
	snapshot, err := c.r.AutoWorkSnapshot()
	if err != nil {
		return err
	}
	reserved, err := c.reservedPending(server)
	if err != nil {
		return err
	}
	if snapshot.ActiveCount+reserved > policy.MaxActiveChallenges {
		return fmt.Errorf("自动接题在办上限已满（上限 %d）", policy.MaxActiveChallenges)
	}
	return nil
}

// WaitForEnvironment parks one reserved candidate when its native environment
// cannot be started because the platform quota is currently occupied. It is
// intentionally separate from generic deferred retries: no cooldown or new
// batch is created while it waits.
func (c *Coordinator) WaitForEnvironment(server, externalID, turnKey string) error {
	server = strings.TrimSpace(server)
	externalID = strings.TrimSpace(externalID)
	if server == "" || externalID == "" {
		return errors.New("server and external_id are required")
	}
	c.gateMu.Lock()
	defer c.gateMu.Unlock()
	var status string
	err := c.p.DB.QueryRow(`SELECT b.status FROM auto_batch b
 JOIN auto_reservation r ON r.batch_id=b.id AND r.server=b.server AND r.external_id=?
 WHERE b.request_key=? AND b.server=?`, externalID, turnKey, server).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("自动接题批次未预留题号 %s", externalID)
	}
	if err != nil {
		return err
	}
	if status != "queued" && status != "running" && status != "materializing" {
		return fmt.Errorf("自动接题批次已结束，不能标记等待环境 %s", externalID)
	}
	var exists bool
	if err := c.p.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM challenges WHERE source=? AND external_id=?)`, server, externalID).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	result, err := c.p.DB.Exec(`UPDATE auto_seen SET status='waiting_environment',attempts=0,updated_ms=?
 WHERE server=? AND external_id=? AND status IN ('reserved','waiting_environment')`,
		time.Now().UnixMilli(), server, externalID)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return fmt.Errorf("候选题号 %s 当前不在自动接题预留状态", externalID)
	}
	return nil
}
