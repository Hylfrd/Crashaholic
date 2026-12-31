package autonomy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/settings"
	"github.com/google/uuid"
)

type Options struct {
	ProviderName          string
	Deadline              time.Time
	MaxEnvironments       int
	MaxSolvers            int
	PollInterval          time.Duration
	DefaultCompletionRule string
	DefaultHintLimit      int
	Runner                TurnRunner
}

type TurnRequest struct {
	ID            string
	Role          string
	ChallengeID   string
	Prompt        string
	Message       string
	WorkDir       string
	TranscriptDir string
	Tools         []tool.CoreTool
	OnTool        func(agent.ToolActivity)
	Emit          func(kind, detail string)
}

// TurnRunner is the narrow boundary shared with the low-level model/tool
// implementation. Tests can supply a deterministic runner without involving a
// model provider.
type TurnRunner interface {
	Run(context.Context, TurnRequest) (string, error)
}

type RunnerFunc func(context.Context, TurnRequest) (string, error)

func (f RunnerFunc) Run(ctx context.Context, req TurnRequest) (string, error) {
	return f(ctx, req)
}

type localTurnRunner struct {
	settings settings.Config
}

func (l localTurnRunner) Run(ctx context.Context, req TurnRequest) (string, error) {
	model, err := l.settings.Model(req.Role)
	if err != nil {
		return "", err
	}
	return agent.RunLocal(ctx, model, agent.LocalTurn{
		ID: req.ID, Role: req.Role,
		WorkDir: req.WorkDir, TranscriptDir: req.TranscriptDir,
		Prompt: req.Prompt, Message: req.Message, Tools: req.Tools,
		OnTool: req.OnTool, Emit: req.Emit,
	})
}

type Runtime struct {
	dir      string
	store    *store
	provider Provider
	cfg      settings.Config
	opts     Options
	runner   TurnRunner

	mu         sync.RWMutex
	providerMu sync.Mutex
	wake       chan int64
	ctx        context.Context
	cancel     context.CancelFunc
	wg         sync.WaitGroup
	started    bool
	closed     bool
}

type Status struct {
	Provider              string `json:"provider"`
	Phase                 string `json:"phase"`
	StartedMS             int64  `json:"started_ms"`
	DeadlineMS            int64  `json:"deadline_ms,omitempty"`
	NowMS                 int64  `json:"now_ms"`
	RemainingSeconds      int64  `json:"remaining_seconds,omitempty"`
	FinishedMS            int64  `json:"finished_ms,omitempty"`
	LastSyncMS            int64  `json:"last_sync_ms,omitempty"`
	LastError             string `json:"last_error,omitempty"`
	ChallengeCount        int    `json:"challenge_count"`
	CompletedChallenges   int    `json:"completed_challenges"`
	CorrectFlags          int    `json:"correct_flags"`
	TotalFlags            int    `json:"total_flags"`
	Score                 int    `json:"score"`
	TotalPossibleScore    int    `json:"total_possible_score"`
	HintsUsed             int    `json:"hints_used"`
	ActiveEnvironments    int    `json:"active_environments"`
	RunningWorkers        int    `json:"running_workers"`
	MaxEnvironments       int    `json:"max_environments"`
	MaxSolvers            int    `json:"max_solvers"`
	DefaultCompletionRule string `json:"default_completion_rule"`
	DefaultHintLimit      int    `json:"default_hint_limit"`
}

func Open(parent context.Context, dir string, cfg settings.Config, provider Provider, opts Options) (*Runtime, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("autonomous runtime requires a project directory")
	}
	if provider == nil {
		return nil, errors.New("autonomous runtime requires a provider")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if opts.ProviderName == "" {
		opts.ProviderName = "provider"
	}
	if opts.MaxEnvironments <= 0 {
		opts.MaxEnvironments = 3
	}
	if opts.MaxSolvers <= 0 {
		opts.MaxSolvers = 4
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = 20 * time.Second
	}
	if opts.DefaultCompletionRule == "" {
		opts.DefaultCompletionRule = "provider"
	}
	if !validCompletionRule(opts.DefaultCompletionRule) {
		return nil, errors.New("default completion rule must be provider, any, or all")
	}
	if opts.DefaultHintLimit < 0 {
		return nil, errors.New("default hint limit must not be negative")
	}
	st, err := openStore(dir)
	if err != nil {
		return nil, err
	}
	if err = st.initRun(opts.ProviderName, opts.Deadline, "prepared"); err != nil {
		st.close()
		return nil, err
	}
	saved, err := st.initSettings(storedSettings{
		MaxEnvironments: opts.MaxEnvironments, MaxSolvers: opts.MaxSolvers,
		DefaultCompletionRule: opts.DefaultCompletionRule, DefaultHintLimit: opts.DefaultHintLimit,
	})
	if err != nil {
		st.close()
		return nil, err
	}
	opts.MaxEnvironments = saved.MaxEnvironments
	opts.MaxSolvers = saved.MaxSolvers
	opts.DefaultCompletionRule = saved.DefaultCompletionRule
	opts.DefaultHintLimit = saved.DefaultHintLimit
	ctx, cancel := context.WithCancel(parent)
	runner := opts.Runner
	if runner == nil {
		runner = localTurnRunner{settings: cfg}
	}
	r := &Runtime{dir: dir, store: st, provider: provider, cfg: cfg, opts: opts,
		runner: runner, wake: make(chan int64, 256), ctx: ctx, cancel: cancel}
	return r, nil
}

func (r *Runtime) Start() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return errors.New("autonomous runtime is closed")
	}
	if r.started {
		r.mu.Unlock()
		return nil
	}
	r.started = true
	r.mu.Unlock()
	if err := r.store.setPhase("running", "", false); err != nil {
		return err
	}
	_, _ = r.store.recordEvent("run_started", "", "", "autonomous run started")
	r.wg.Add(1)
	go r.loop()
	if queued, err := r.store.queuedTurnIDs("main"); err == nil {
		for _, id := range queued {
			r.signalTurn(id)
		}
	}
	_, _ = r.queueMainMessage("Autonomous run started. Reconcile the benchmark state and act without waiting for user input.", "system")
	return nil
}

func (r *Runtime) Close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	started := r.started
	r.mu.Unlock()
	r.cancel()
	if started {
		r.wg.Wait()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	envs, _ := r.store.activeEnvironments()
	for _, env := range envs {
		_ = r.provider.CloseEnvironment(ctx, env.ChallengeID)
	}
	if _, phase, _, _, _, _, _, err := r.store.runMeta(); err == nil && (phase == "prepared" || phase == "running") {
		_ = r.store.setPhase("stopped", "", true)
	}
	return r.store.close()
}

func (r *Runtime) loop() {
	defer r.wg.Done()
	ticker := time.NewTicker(r.opts.PollInterval)
	defer ticker.Stop()
	lastMainError := time.Time{}
	for {
		select {
		case <-r.ctx.Done():
			return
		case turnID := <-r.wake:
			turn, err := r.store.turn(turnID)
			if err != nil || turn.Status != "queued" {
				continue
			}
			message := turn.Message
			if changed, err := r.syncOnce(r.ctx); err == nil && changed {
				message += "\nProvider snapshot changed before this turn."
			}
			if r.deadlinePassed() {
				r.terminate("deadline", "benchmark deadline reached", false)
				return
			}
			if err := r.runMainTurn(turnID, message); err != nil {
				lastMainError = time.Now()
				_ = r.store.setPhase("running", err.Error(), false)
				_, _ = r.store.recordEvent("main_failed", "", r.mainID(), err.Error())
			}
			if r.allCompleted() {
				r.terminate("completed", "", true)
				return
			}
		case <-ticker.C:
			if r.deadlinePassed() {
				r.terminate("deadline", "benchmark deadline reached", false)
				return
			}
			changed, err := r.syncOnce(r.ctx)
			if err != nil {
				_ = r.store.setPhase("running", err.Error(), false)
				_, _ = r.store.recordEvent("sync_failed", "", "", err.Error())
				continue
			}
			if changed {
				_ = r.store.setPhase("running", "", false)
				r.enqueue("[benchmark snapshot changed]\n" + r.stateDigest())
			} else if time.Since(lastMainError) > 5*r.opts.PollInterval && r.hasActionableWork() {
				lastMainError = time.Time{}
				r.enqueue("[periodic autonomous review]\n" + r.stateDigest())
			}
			if queued, queueErr := r.store.queuedTurnIDs("main"); queueErr == nil {
				for _, id := range queued {
					r.signalTurn(id)
				}
			}
		}
	}
}

func (r *Runtime) terminate(phase, detail string, success bool) {
	_ = r.store.setPhase(phase, detail, true)
	_, _ = r.store.recordEvent("run_finished", "", "", phase)
}

func (r *Runtime) signalTurn(id int64) {
	select {
	case r.wake <- id:
	default:
	}
}

func (r *Runtime) queueMainMessage(message, source string) (TurnView, error) {
	turn, err := r.store.queueTurn(r.mainID(), "main", "", source, message)
	if err != nil {
		return TurnView{}, err
	}
	r.signalTurn(turn.ID)
	return turn, nil
}

func (r *Runtime) enqueue(message string) {
	_, _ = r.queueMainMessage(message, "system")
}

func (r *Runtime) deadlinePassed() bool {
	_, _, _, deadline, _, _, _, err := r.store.runMeta()
	return err == nil && deadline > 0 && time.Now().UnixMilli() >= deadline
}

func (r *Runtime) mainID() string {
	return "main-" + uuid.NewSHA1(uuid.NameSpaceOID, []byte(r.dir)).String()
}

func (r *Runtime) mainDirs() (work, transcript string) {
	base := filepath.Join(r.dir, "autonomy", "session", r.mainID())
	return filepath.Join(base, "work"), filepath.Join(base, "transcript")
}

func (r *Runtime) ensureMainWorkspace() (work, transcript string, err error) {
	work, transcript = r.mainDirs()
	err = errors.Join(os.MkdirAll(work, 0700), os.MkdirAll(transcript, 0700))
	return
}

func (r *Runtime) solverDirs(id string) (work, transcript, source, shared string) {
	base := filepath.Join(r.dir, "autonomy", "session", id)
	root := filepath.Join(r.dir, "autonomy")
	return filepath.Join(base, "work"), filepath.Join(base, "transcript"),
		filepath.Join(root, "shared", "source"), filepath.Join(root, "shared")
}

func (r *Runtime) syncOnce(ctx context.Context) (bool, error) {
	r.providerMu.Lock()
	defer r.providerMu.Unlock()
	snapshot, err := r.provider.Snapshot(ctx)
	if err != nil {
		return false, err
	}
	changed, err := r.updateSnapshot(snapshot)
	if err != nil {
		return false, err
	}
	_, _ = r.store.db.Exec(`UPDATE auto_run SET last_sync_ms=? WHERE id=1`, nowMS())
	if changed {
		_, _ = r.store.recordEvent("snapshot_changed", "", "", fmt.Sprintf("%d challenges observed", len(snapshot.Challenges)))
	}
	if !snapshot.Deadline.IsZero() {
		_, _ = r.store.db.Exec(`UPDATE auto_run SET deadline_ms=? WHERE id=1`, snapshot.Deadline.UnixMilli())
	}
	r.reconcileEnvironments(snapshot)
	return changed, nil
}

func (r *Runtime) updateSnapshot(snapshot RunSnapshot) (bool, error) {
	tx, err := r.store.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	now := nowMS()
	changed := false
	for _, in := range snapshot.Challenges {
		if strings.TrimSpace(in.ExternalID) == "" {
			return false, errors.New("provider snapshot contains a challenge without external_id")
		}
		addresses := addressesJSON(in.ContainerAddresses)
		var old UpdatedComparison
		err = tx.QueryRow(`SELECT total_score,cumulative_score,flag_count,correct_flag_count,is_completed,
 container_status,addresses FROM auto_challenges WHERE external_id=?`, in.ExternalID).Scan(
			&old.TotalScore, &old.CumulativeScore, &old.FlagCount, &old.CorrectFlagCount, &old.IsCompleted,
			&old.ContainerStatus, &old.Addresses)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		if errors.Is(err, sql.ErrNoRows) || old != (UpdatedComparison{
			TotalScore: in.TotalScore, CumulativeScore: in.CumulativeScore, FlagCount: in.FlagCount,
			CorrectFlagCount: in.CorrectFlagCount, IsCompleted: in.IsCompleted,
			ContainerStatus: in.ContainerStatus, Addresses: addresses,
		}) {
			changed = true
		}
		_, err = tx.Exec(`INSERT INTO auto_challenges(external_id,name,description,difficulty,level,
 total_score,cumulative_score,flag_count,correct_flag_count,is_completed,container_status,addresses,
 completion_rule,hint_limit,created_ms,updated_ms)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
 ON CONFLICT(external_id) DO UPDATE SET name=excluded.name,description=excluded.description,
 difficulty=excluded.difficulty,level=excluded.level,total_score=excluded.total_score,
 cumulative_score=excluded.cumulative_score,flag_count=excluded.flag_count,
 correct_flag_count=excluded.correct_flag_count,is_completed=excluded.is_completed,
 container_status=excluded.container_status,addresses=excluded.addresses,updated_ms=excluded.updated_ms`,
			in.ExternalID, in.Name, in.Description, in.Difficulty, in.Level, in.TotalScore,
			in.CumulativeScore, in.FlagCount, in.CorrectFlagCount, boolInt(in.IsCompleted),
			in.ContainerStatus, addresses, r.opts.DefaultCompletionRule, r.opts.DefaultHintLimit, now, now)
		if err != nil {
			return false, err
		}
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return changed, nil
}

func (r *Runtime) reconcileEnvironments(snapshot RunSnapshot) {
	current, err := r.store.activeEnvironments()
	if err != nil {
		return
	}
	byChallenge := make(map[string]EnvironmentState, len(current))
	for _, env := range current {
		byChallenge[env.ChallengeID] = env
	}
	for _, challenge := range snapshot.Challenges {
		env, exists := byChallenge[challenge.ExternalID]
		if !exists {
			continue
		}
		if challenge.ContainerStatus == "stopped" || challenge.ContainerStatus == "stop_pending" {
			_, _ = r.store.db.Exec(`DELETE FROM auto_environments WHERE challenge_id=? AND lease_id=?`,
				challenge.ExternalID, env.LeaseID)
			continue
		}
		if challenge.ContainerStatus == "available" && len(challenge.ContainerAddresses) > 0 {
			env.State = "ready"
			env.Addresses = append([]string(nil), challenge.ContainerAddresses...)
			env.UpdatedMS = nowMS()
			_ = r.store.saveEnvironment(env)
		}
	}
}

type UpdatedComparison struct {
	TotalScore       int
	CumulativeScore  int
	FlagCount        int
	CorrectFlagCount int
	IsCompleted      bool
	ContainerStatus  string
	Addresses        string
}

func (r *Runtime) effectiveComplete(c ChallengeProgress) bool {
	knownAccepted := max(c.AcceptedFlags, c.CorrectFlagCount)
	switch c.CompletionRule {
	case "any":
		return knownAccepted > 0 || c.IsCompleted
	case "all":
		return c.FlagCount > 0 && knownAccepted >= c.FlagCount
	default:
		return c.IsCompleted
	}
}

func (r *Runtime) allCompleted() bool {
	all, err := r.store.challenges()
	if err != nil || len(all) == 0 {
		return false
	}
	for _, c := range all {
		if !r.effectiveComplete(c) {
			return false
		}
	}
	return true
}

func (r *Runtime) hasActionableWork() bool {
	pending, err := r.store.pendingSubmissions()
	if err == nil && len(pending) > 0 {
		return true
	}
	running, err := r.store.runningSessions()
	return err == nil && running > 0
}

func (r *Runtime) Status() (Status, error) {
	provider, phase, started, deadline, finished, lastSync, lastError, err := r.store.runMeta()
	if err != nil {
		return Status{}, err
	}
	challenges, err := r.store.challenges()
	if err != nil {
		return Status{}, err
	}
	status := Status{Provider: provider, Phase: phase, StartedMS: started, DeadlineMS: deadline,
		NowMS: time.Now().UnixMilli(), FinishedMS: finished, LastSyncMS: lastSync, LastError: lastError}
	if deadline > 0 {
		remaining := deadline - status.NowMS
		if remaining > 0 {
			status.RemainingSeconds = (remaining + 999) / 1000
		}
	}
	for _, c := range challenges {
		status.ChallengeCount++
		if r.effectiveComplete(c) {
			status.CompletedChallenges++
		}
		status.CorrectFlags += c.CorrectFlagCount
		status.TotalFlags += c.FlagCount
		status.Score += c.CumulativeScore
		status.TotalPossibleScore += c.TotalScore
		status.HintsUsed += c.HintsUsed
	}
	active, _ := r.store.activeEnvironments()
	status.ActiveEnvironments = len(active)
	status.RunningWorkers, _ = r.store.runningSessions()
	r.mu.RLock()
	status.MaxEnvironments = r.opts.MaxEnvironments
	status.MaxSolvers = r.opts.MaxSolvers
	status.DefaultCompletionRule = r.opts.DefaultCompletionRule
	status.DefaultHintLimit = r.opts.DefaultHintLimit
	r.mu.RUnlock()
	return status, nil
}

type RuntimeSettings struct {
	DeadlineMS            int64  `json:"deadline_ms,omitempty"`
	MaxEnvironments       int    `json:"max_environments"`
	MaxSolvers            int    `json:"max_solvers"`
	DefaultCompletionRule string `json:"default_completion_rule"`
	DefaultHintLimit      int    `json:"default_hint_limit"`
}

func (r *Runtime) Settings() (RuntimeSettings, error) {
	saved, err := r.store.settings()
	if err != nil {
		return RuntimeSettings{}, err
	}
	_, _, _, deadline, _, _, _, err := r.store.runMeta()
	if err != nil {
		return RuntimeSettings{}, err
	}
	return RuntimeSettings{
		DeadlineMS: deadline, MaxEnvironments: saved.MaxEnvironments, MaxSolvers: saved.MaxSolvers,
		DefaultCompletionRule: saved.DefaultCompletionRule, DefaultHintLimit: saved.DefaultHintLimit,
	}, nil
}

func (r *Runtime) Configure(settings RuntimeSettings) (RuntimeSettings, error) {
	if settings.MaxEnvironments < 1 || settings.MaxEnvironments > 100 {
		return RuntimeSettings{}, errors.New("max environments must be between 1 and 100")
	}
	if settings.MaxSolvers < 1 || settings.MaxSolvers > 100 {
		return RuntimeSettings{}, errors.New("max solvers must be between 1 and 100")
	}
	if !validCompletionRule(settings.DefaultCompletionRule) {
		return RuntimeSettings{}, errors.New("completion rule must be provider, any, or all")
	}
	if settings.DefaultHintLimit < 0 || settings.DefaultHintLimit > 10000 {
		return RuntimeSettings{}, errors.New("default hint limit is out of range")
	}
	if settings.DeadlineMS < 0 {
		return RuntimeSettings{}, errors.New("deadline must not be negative")
	}
	saved := storedSettings{
		MaxEnvironments: settings.MaxEnvironments, MaxSolvers: settings.MaxSolvers,
		DefaultCompletionRule: settings.DefaultCompletionRule, DefaultHintLimit: settings.DefaultHintLimit,
	}
	if err := r.store.saveSettings(saved, settings.DeadlineMS, true); err != nil {
		return RuntimeSettings{}, err
	}
	r.mu.Lock()
	r.opts.MaxEnvironments = saved.MaxEnvironments
	r.opts.MaxSolvers = saved.MaxSolvers
	r.opts.DefaultCompletionRule = saved.DefaultCompletionRule
	r.opts.DefaultHintLimit = saved.DefaultHintLimit
	r.mu.Unlock()
	_, _ = r.store.recordEvent("runtime_configured", "", r.mainID(),
		fmt.Sprintf("max_env=%d max_solvers=%d rule=%s hint_limit=%d",
			saved.MaxEnvironments, saved.MaxSolvers, saved.DefaultCompletionRule, saved.DefaultHintLimit))
	return r.Settings()
}

func (r *Runtime) Challenges() ([]ChallengeProgress, error) {
	return r.store.challenges()
}

func (r *Runtime) Sessions() ([]SessionRecord, error) { return r.store.sessions() }

func (r *Runtime) Events(after int64) ([]Event, error) { return r.store.events(after, 200) }

func (r *Runtime) Cursor() (int64, error) { return r.store.cursor() }

// ViewSessions returns the AutoMain identity plus every concrete Solver
// session. Main is durable even before its first queued turn is created.
func (r *Runtime) ViewSessions() ([]SessionRecord, error) {
	main, err := r.store.mainRecord(r.mainID())
	if err != nil {
		return nil, err
	}
	solvers, err := r.store.sessions()
	if err != nil {
		return nil, err
	}
	for i := range solvers {
		_ = r.store.db.QueryRow(`SELECT count(*) FROM auto_turns WHERE session_id=? AND status='queued'`, solvers[i].ID).
			Scan(&solvers[i].Pending)
	}
	return append([]SessionRecord{main}, solvers...), nil
}

// History returns durable Main or Solver turns with their tool activities in
// chronological order.
func (r *Runtime) History(sessionID string) ([]TurnView, error) {
	return r.store.history(strings.TrimSpace(sessionID), 200)
}

// Preview returns the currently running turn for one Main or Solver session.
// A zero ID means that session has no running turn.
func (r *Runtime) Preview(sessionID string) (TurnPreview, error) {
	return r.store.preview(strings.TrimSpace(sessionID))
}

func (r *Runtime) SendMainMessage(message string) error {
	return r.SendMessage(message)
}

func (r *Runtime) SendMessage(message string) error {
	r.mu.RLock()
	started, closed := r.started, r.closed
	r.mu.RUnlock()
	if !started || closed {
		return errors.New("autonomous run is not active")
	}
	message = strings.TrimSpace(message)
	if message == "" {
		return errors.New("message is empty")
	}
	_, err := r.queueMainMessage(message, "user")
	return err
}

func (r *Runtime) stateDigest() string {
	status, err := r.Status()
	if err != nil {
		return "status unavailable"
	}
	b, _ := json.Marshal(status)
	return string(b)
}
