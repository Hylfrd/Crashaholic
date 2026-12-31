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
	ProviderName    string
	Deadline        time.Time
	MaxEnvironments int
	MaxSolvers      int
	PollInterval    time.Duration
	Runner          TurnRunner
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
	wake       chan string
	ctx        context.Context
	cancel     context.CancelFunc
	wg         sync.WaitGroup
	started    bool
	closed     bool
}

type Status struct {
	Provider            string `json:"provider"`
	Phase               string `json:"phase"`
	StartedMS           int64  `json:"started_ms"`
	DeadlineMS          int64  `json:"deadline_ms,omitempty"`
	FinishedMS          int64  `json:"finished_ms,omitempty"`
	LastSyncMS          int64  `json:"last_sync_ms,omitempty"`
	LastError           string `json:"last_error,omitempty"`
	ChallengeCount      int    `json:"challenge_count"`
	CompletedChallenges int    `json:"completed_challenges"`
	CorrectFlags        int    `json:"correct_flags"`
	TotalFlags          int    `json:"total_flags"`
	Score               int    `json:"score"`
	TotalPossibleScore  int    `json:"total_possible_score"`
	HintsUsed           int    `json:"hints_used"`
	ActiveEnvironments  int    `json:"active_environments"`
	RunningWorkers      int    `json:"running_workers"`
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
	st, err := openStore(dir)
	if err != nil {
		return nil, err
	}
	if err = st.initRun(opts.ProviderName, opts.Deadline, "prepared"); err != nil {
		st.close()
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	runner := opts.Runner
	if runner == nil {
		runner = localTurnRunner{settings: cfg}
	}
	r := &Runtime{dir: dir, store: st, provider: provider, cfg: cfg, opts: opts,
		runner: runner, wake: make(chan string, 32), ctx: ctx, cancel: cancel}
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
	r.notify("Autonomous run started. Reconcile the benchmark state and act without waiting for user input.")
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
		case message := <-r.wake:
			if changed, err := r.syncOnce(r.ctx); err == nil && changed {
				message += "\nProvider snapshot changed before this turn."
			}
			if r.deadlinePassed() {
				r.terminate("deadline", "benchmark deadline reached", false)
				return
			}
			if err := r.runMain(message); err != nil {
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
		}
	}
}

func (r *Runtime) terminate(phase, detail string, success bool) {
	_ = r.store.setPhase(phase, detail, true)
	_, _ = r.store.recordEvent("run_finished", "", "", phase)
}

func (r *Runtime) notify(message string) {
	select {
	case r.wake <- message:
	default:
	}
}

func (r *Runtime) enqueue(message string) { r.notify(message) }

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
 total_score,cumulative_score,flag_count,correct_flag_count,is_completed,container_status,addresses,created_ms,updated_ms)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)
 ON CONFLICT(external_id) DO UPDATE SET name=excluded.name,description=excluded.description,
 difficulty=excluded.difficulty,level=excluded.level,total_score=excluded.total_score,
 cumulative_score=excluded.cumulative_score,flag_count=excluded.flag_count,
 correct_flag_count=excluded.correct_flag_count,is_completed=excluded.is_completed,
 container_status=excluded.container_status,addresses=excluded.addresses,updated_ms=excluded.updated_ms`,
			in.ExternalID, in.Name, in.Description, in.Difficulty, in.Level, in.TotalScore,
			in.CumulativeScore, in.FlagCount, in.CorrectFlagCount, boolInt(in.IsCompleted),
			in.ContainerStatus, addresses, now, now)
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
		FinishedMS: finished, LastSyncMS: lastSync, LastError: lastError}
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
	return status, nil
}

func (r *Runtime) Challenges() ([]ChallengeProgress, error) {
	return r.store.challenges()
}

func (r *Runtime) Sessions() ([]SessionRecord, error) { return r.store.sessions() }

func (r *Runtime) Events(after int64) ([]Event, error) { return r.store.events(after, 200) }

func (r *Runtime) Cursor() (int64, error) { return r.store.cursor() }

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
	return func() error {
		r.notify(message)
		return nil
	}()
}

func (r *Runtime) stateDigest() string {
	status, err := r.Status()
	if err != nil {
		return "status unavailable"
	}
	b, _ := json.Marshal(status)
	return string(b)
}
