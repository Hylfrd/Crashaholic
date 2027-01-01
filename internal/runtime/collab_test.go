package runtime

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func openCollabRuntime(t *testing.T, mode string) (*Engine, *project.Project) {
	t.Helper()
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, err := project.Create(cfg.Root, "collab-"+mode, mode)
	if err != nil {
		t.Fatal(err)
	}
	r, err := OpenPaused(t.Context(), p, cfg, func(context.Context, agent.Config, agent.LocalTurn) (string, error) {
		return "ok", nil
	})
	if err != nil {
		_ = p.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		r.Close()
		_ = p.Close()
	})
	return r, p
}

func triageFor(t *testing.T, r *Engine, challengeID string) project.Session {
	t.Helper()
	sessions, err := r.P.Sessions(challengeID)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sessions {
		if s.Role == "triage" {
			return s
		}
	}
	t.Fatal("missing triage session")
	return project.Session{}
}

func importCollabChallenge(t *testing.T, r *Engine, name, externalID string) project.Challenge {
	t.Helper()
	in := project.Input{Name: name, Description: "fixture " + name}
	if externalID != "" {
		in.Source, in.ExternalID = "fixture", externalID
	}
	c, _, err := r.P.Import(in)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.intake(c); err != nil {
		t.Fatal(err)
	}
	return c
}

func unpauseHeld(t *testing.T, r *Engine) {
	t.Helper()
	r.mu.Lock()
	r.hold = true
	r.paused = false
	r.mu.Unlock()
	if _, err := r.P.DB.Exec(`UPDATE options SET paused=0 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
}

func TestTurnPriorityAndUrgentNoticeCoalesce(t *testing.T) {
	r, _ := openCollabRuntime(t, "manual")
	r.mu.Lock()
	r.hold = true
	r.mu.Unlock()
	main, err := r.P.Session(r.P.Info.MainID)
	if err != nil {
		t.Fatal(err)
	}
	lowID, err := r.enqueuePriority(main, "low priority report", "report:low", 0)
	if err != nil {
		t.Fatal(err)
	}
	firstID, err := r.enqueueMainUrgent("help", "first help")
	if err != nil {
		t.Fatal(err)
	}
	secondID, err := r.enqueueMainUrgent("help", "second help")
	if err != nil || secondID != firstID {
		t.Fatalf("urgent notices were not coalesced: first=%d second=%d err=%v", firstID, secondID, err)
	}
	var message string
	var priority int
	if err := r.P.DB.QueryRow(`SELECT message,priority FROM turns WHERE id=?`, firstID).Scan(&message, &priority); err != nil {
		t.Fatal(err)
	}
	if priority != 80 || !strings.Contains(message, "first help") || !strings.Contains(message, "second help") {
		t.Fatalf("urgent turn priority=%d message=%q", priority, message)
	}
	var lowPriority int
	if err := r.P.DB.QueryRow(`SELECT priority FROM turns WHERE id=?`, lowID).Scan(&lowPriority); err != nil || lowPriority != 0 {
		t.Fatalf("low priority=%d err=%v", lowPriority, err)
	}
	// Direct user input outranks the urgent notice but loses no coalescing.
	userID, err := r.enqueuePriority(main, "user question", "user:test-priority", 100)
	if err != nil {
		t.Fatal(err)
	}
	var gotPriority int
	if err := r.P.DB.QueryRow(`SELECT priority FROM turns WHERE id=?`, userID).Scan(&gotPriority); err != nil || gotPriority != 100 {
		t.Fatalf("user priority=%d err=%v", gotPriority, err)
	}
}

func TestSchedulerRunsHighPriorityMainTurnFirst(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Providers["fixture"] = settings.Provider{Protocol: "openai", BaseURL: "http://localhost/v1"}
	cfg.Models["default"] = settings.Model{ProviderID: "fixture", Name: "fixture"}
	p, err := project.Create(cfg.Root, "priority-order", "manual")
	if err != nil {
		t.Fatal(err)
	}
	seen := make(chan string, 8)
	r, err := OpenPaused(t.Context(), p, cfg, func(ctx context.Context, _ agent.Config, turn agent.LocalTurn) (string, error) {
		seen <- turn.Message
		return "ok", nil
	})
	if err != nil {
		_ = p.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		r.Close()
		_ = p.Close()
	})
	r.mu.Lock()
	r.hold = true
	r.paused = false
	r.mu.Unlock()
	if _, err := p.DB.Exec(`UPDATE options SET paused=0 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	main, err := p.Session(r.P.Info.MainID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.enqueuePriority(main, "low", "report:low", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := r.enqueueMainUrgent("help", "urgent"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.enqueuePriority(main, "user", "user:priority-order", 100); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	r.hold = false
	r.mu.Unlock()
	pulse(r.wake)
	var got []string
	deadline := time.After(5 * time.Second)
	for len(got) < 3 {
		select {
		case msg := <-seen:
			got = append(got, msg)
		case <-deadline:
			t.Fatalf("timed out waiting for scheduled turns: %v", got)
		}
	}
	if !strings.Contains(got[0], "user") || !strings.Contains(got[1], "urgent") || !strings.Contains(got[2], "low") {
		t.Fatalf("priority order=%q", got)
	}
}

func TestManualUserHelpWaitAnswerAndAutoRefusal(t *testing.T) {
	r, _ := openCollabRuntime(t, "manual")
	c := importCollabChallenge(t, r, "OCR 题", "")
	unpauseHeld(t, r)
	triage := triageFor(t, r, c.ID)
	manualHelpExposed, manualEnvironmentExposed := false, false
	for _, available := range r.tools(triage) {
		manualHelpExposed = manualHelpExposed || available.Name() == "request_user_help"
		manualEnvironmentExposed = manualEnvironmentExposed || available.Name() == "request_environment"
	}
	if !manualHelpExposed || !manualEnvironmentExposed {
		t.Fatalf("manual tools: help=%v environment=%v", manualHelpExposed, manualEnvironmentExposed)
	}
	if !strings.Contains(r.prompt(triage), "request_user_help") {
		t.Fatal("manual prompt omitted request_user_help")
	}
	// Publish a real evidence artifact from the triage work directory.
	if err := os.WriteFile(filepath.Join(triage.WorkDir, "evidence.png"), []byte("fake png evidence"), 0600); err != nil {
		t.Fatal(err)
	}
	rel, artifactID, err := r.P.PublishWithID(triage.ID, "evidence.png")
	if err != nil || rel == "" || artifactID == "" {
		t.Fatalf("publish evidence: rel=%q id=%q err=%v", rel, artifactID, err)
	}
	got, err := r.RequestUserHelp(triage.ID, "图中最后两位是 d1 还是 dd？", artifactID)
	if err != nil {
		t.Fatal(err)
	}
	requestID, _ := got["request_id"].(string)
	if requestID == "" {
		t.Fatalf("missing request id: %+v", got)
	}
	again, err := r.RequestUserHelp(triage.ID, "图中最后两位是 d1 还是 dd？", artifactID)
	if err != nil || again["request_id"] != requestID || again["duplicate"] != true {
		t.Fatalf("duplicate help request changed result: %+v err=%v", again, err)
	}
	team, err := r.team(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(team) == 0 || team[0].State != "waiting_user" {
		t.Fatalf("requester did not enter waiting_user: %+v", team)
	}
	state, err := r.control(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if task := state.taskState(c.Version, team); task != "waiting_user" {
		t.Fatalf("task state=%q", task)
	}
	var urgentID int64
	var urgentPriority int
	if err := r.P.DB.QueryRow(`SELECT id,priority FROM turns WHERE session_id=? AND request_key LIKE 'system:urgent:help:%'`, r.P.Info.MainID).Scan(&urgentID, &urgentPriority); err != nil {
		t.Fatal(err)
	}
	if urgentPriority != 80 {
		t.Fatalf("help notice priority=%d", urgentPriority)
	}
	if _, err := r.AnswerUserHelp(requestID, "是 dd，两位都是 d"); err != nil {
		t.Fatal(err)
	}
	if r.sessionWaiting(triage.ID, c.ID, c.Version) {
		t.Fatal("requester still waiting after answer")
	}
	var answerTurn string
	if err := r.P.DB.QueryRow(`SELECT message FROM turns WHERE request_key=?`, "help-answer:"+requestID).Scan(&answerTurn); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(answerTurn, "两位都是 d") || !strings.Contains(answerTurn, "真实用户") {
		t.Fatalf("answer turn=%q", answerTurn)
	}
	// Auto projects must reject the same capability in Engine, not just hide it.
	ar, _ := openCollabRuntime(t, "auto")
	ac := importCollabChallenge(t, ar, "auto help", "")
	at := triageFor(t, ar, ac.ID)
	autoHelpExposed, autoEnvironmentExposed, autoHelpMentioned := false, false, false
	for _, available := range ar.tools(at) {
		autoHelpExposed = autoHelpExposed || available.Name() == "request_user_help"
		autoEnvironmentExposed = autoEnvironmentExposed || available.Name() == "request_environment"
		autoHelpMentioned = autoHelpMentioned || strings.Contains(available.Description(), "request_user_help")
	}
	if autoHelpExposed || autoHelpMentioned {
		t.Fatalf("auto tools mention request_user_help: exposed=%v mentioned=%v", autoHelpExposed, autoHelpMentioned)
	}
	if !autoEnvironmentExposed {
		t.Fatal("auto project removed request_environment")
	}
	if strings.Contains(ar.prompt(at), "request_user_help") {
		t.Fatal("auto prompt mentioned request_user_help")
	}
	if _, err := ar.RequestUserHelp(at.ID, "should fail", ""); err == nil {
		t.Fatal("automatic project accepted request_user_help")
	}
}

func TestManualEnvironmentWaitsThenProvideUpdatesSlotWithoutNewVersion(t *testing.T) {
	r, _ := openCollabRuntime(t, "manual")
	c := importCollabChallenge(t, r, "container challenge", "")
	unpauseHeld(t, r)
	triage := triageFor(t, r, c.ID)
	got, err := r.RequestEnvironment(triage.ID, "需要连接远程 pwn 服务", "已完成静态逆向", "tcp host:port")
	if err != nil || got["status"] != "awaiting_user" {
		t.Fatalf("request environment=%+v err=%v", got, err)
	}
	team, err := r.team(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(team) == 0 || team[0].State != "waiting_user_environment" {
		t.Fatalf("team state=%+v", team)
	}
	state, _ := r.control(c.ID)
	if task := state.taskState(c.Version, team); task != "waiting_user_environment" {
		t.Fatalf("task state=%q", task)
	}
	provided, err := r.ProvideEnvironment(c.ID, "10.0.0.8:31337")
	if err != nil {
		t.Fatal(err)
	}
	updated, err := r.P.Challenge(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Version != c.Version {
		t.Fatalf("environment changed source version: got %d want %d", updated.Version, c.Version)
	}
	env, err := r.readEnvironment(c.ID, c.Version)
	if err != nil || env.State != "ready" {
		t.Fatalf("environment=%+v err=%v", env, err)
	}
	slot, err := r.P.EnvironmentSlot(c.ID, "primary")
	if err != nil || slot.State != "ready" || slot.Revision != 1 {
		t.Fatalf("slot=%+v err=%v", slot, err)
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(slot.Connection), &raw); err != nil || raw["details"] != "10.0.0.8:31337" {
		t.Fatalf("environment json=%s err=%v", slot.Connection, err)
	}
	if provided["resumed_session_id"] != triage.ID || provided["slot_revision"] != 1 {
		t.Fatalf("provide result=%+v", provided)
	}
	var resumed int
	if err := r.P.DB.QueryRow(`SELECT count(*) FROM turns WHERE session_id=? AND request_key=?`,
		triage.ID, "environment-ready:"+c.ID+":1:"+triage.ID).Scan(&resumed); err != nil || resumed != 1 {
		t.Fatalf("resume turns=%d err=%v", resumed, err)
	}
}

func TestAutoEnvironmentMainDecisionLeaseReleaseAndHandoff(t *testing.T) {
	r, p := openCollabRuntime(t, "auto")
	if _, err := p.DB.Exec(`UPDATE environment_policy SET max_environments=1,lease_ms=1200000 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	type item struct {
		name, ext, difficulty string
		c                     project.Challenge
	}
	var all []item
	for _, x := range []item{{name: "Hard Case", ext: "auto-hard", difficulty: "hard"}, {name: "Easy Case", ext: "auto-easy", difficulty: "easy"}, {name: "Medium Case", ext: "auto-medium", difficulty: "medium"}} {
		if err := r.RecordSkeleton("fixture", x.ext, x.name, x.difficulty); err != nil {
			t.Fatal(err)
		}
		x.c = importCollabChallenge(t, r, x.name, x.ext)
		all = append(all, x)
	}
	// Queue in hard, easy, medium order. Runtime asks Main but selects nothing.
	for _, x := range all {
		triage := triageFor(t, r, x.c.ID)
		if _, err := r.RequestEnvironment(triage.ID, "need container", "static done", "tcp"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.RequestEnvironmentReady(triageFor(t, r, all[1].c.ID).ID, "", "", "", true); err != nil {
		t.Fatal(err)
	}
	board, err := r.EnvironmentBoard("fixture")
	if err != nil {
		t.Fatal(err)
	}
	waiting, _ := board["waiting"].([]map[string]any)
	if len(waiting) != 3 || waiting[0]["challenge_id"] != all[1].c.ID || waiting[0]["ready"] != true {
		t.Fatalf("ready request was not ordered first: %+v", waiting)
	}
	// ProcessEnvironments uses the snapshot active ids.
	var ids []string
	for _, x := range all {
		ids = append(ids, x.c.ID)
	}
	snapshot := AutoWorkSnapshot{Mode: "auto", InWindow: true, Server: "fixture", ActiveChallengeIDs: ids}
	if _, err := p.DB.Exec(`UPDATE options SET server='fixture',paused=0,manual_start=1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if err := r.ProcessEnvironments(snapshot); err != nil {
		t.Fatal(err)
	}
	var reviewTurns, activeLeases int
	if err := p.DB.QueryRow(`SELECT count(*) FROM turns WHERE request_key LIKE 'auto:env-review:%'`).Scan(&reviewTurns); err != nil || reviewTurns != 1 {
		t.Fatalf("review turns=%d err=%v", reviewTurns, err)
	}
	if err := p.DB.QueryRow(`SELECT count(*) FROM environment_leases WHERE state IN ('active','releasing')`).Scan(&activeLeases); err != nil || activeLeases != 0 {
		t.Fatalf("runtime allocated without Main: leases=%d err=%v", activeLeases, err)
	}
	if _, err := r.AllocateEnvironment("fixture", all[1].c.ID, ""); err != nil {
		t.Fatal(err)
	}
	easy, _ := r.readEnvironment(all[1].c.ID, all[1].c.Version)
	medium, _ := r.readEnvironment(all[2].c.ID, all[2].c.Version)
	hard, _ := r.readEnvironment(all[0].c.ID, all[0].c.Version)
	if easy.State != "starting" || medium.State != "queued" || hard.State != "queued" {
		t.Fatalf("unexpected allocation easy=%s medium=%s hard=%s", easy.State, medium.State, hard.State)
	}
	if easy.Priority != 1 || medium.Priority != 2 || hard.Priority != 3 {
		t.Fatalf("priorities easy=%d medium=%d hard=%d", easy.Priority, medium.Priority, hard.Priority)
	}
	var envTurnKey string
	if err := p.DB.QueryRow(`SELECT request_key FROM turns WHERE request_key LIKE 'auto:env:%' AND request_key NOT LIKE 'auto:env-release:%'`).Scan(&envTurnKey); err != nil {
		t.Fatal(err)
	}
	if envTurnKey != "auto:env:"+easy.LeaseID {
		t.Fatalf("environment turn key=%q lease=%q", envTurnKey, easy.LeaseID)
	}
	// Register the environment on a new revision; ready lease must remain active.
	in, err := p.Input(all[1].c.ID)
	if err != nil {
		t.Fatal(err)
	}
	in.Environment = json.RawMessage(`{"host":"127.0.0.1","port":31337}`)
	in.SupplementsApplied = true
	updated, _, err := p.Import(in)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.intake(updated); err != nil {
		t.Fatal(err)
	}
	ready, err := r.readEnvironment(updated.ID, updated.Version)
	if err != nil || ready.State != "ready" || ready.LeaseID != easy.LeaseID {
		t.Fatalf("ready=%+v err=%v", ready, err)
	}
	var leaseVersion int
	if err := p.DB.QueryRow(`SELECT version FROM environment_leases WHERE id=? AND state='active'`, easy.LeaseID).Scan(&leaseVersion); err != nil || leaseVersion != updated.Version {
		t.Fatalf("lease version=%d want=%d err=%v", leaseVersion, updated.Version, err)
	}
	// Main explicitly hands easy's slot to medium. The decision is durable only
	// after the old platform environment has finished cleanup.
	if _, err := r.AllocateEnvironment("fixture", all[2].c.ID, updated.ID); err != nil {
		t.Fatal(err)
	}
	var leaseState string
	if err := p.DB.QueryRow(`SELECT state FROM environment_leases WHERE id=?`, easy.LeaseID).Scan(&leaseState); err != nil || leaseState != "releasing" {
		t.Fatalf("lease state=%q err=%v", leaseState, err)
	}
	releaseKey := "auto:env-release:" + easy.LeaseID
	if _, err := p.DB.Exec(`UPDATE turns SET status='completed',started_ms=?,finished_ms=? WHERE request_key=?`, time.Now().UnixMilli(), time.Now().UnixMilli(), releaseKey); err != nil {
		t.Fatal(err)
	}
	if err := r.ProcessEnvironments(snapshot); err != nil {
		t.Fatal(err)
	}
	medium, _ = r.readEnvironment(all[2].c.ID, all[2].c.Version)
	if medium.State != "starting" {
		t.Fatalf("medium was not allocated after release: %+v", medium)
	}
	mediumLease := medium.LeaseID
	// Closing the schedule releases an active lease and requeues the challenge;
	// cleanup is allowed while closed, but no new lease is allocated.
	closed := snapshot
	closed.Paused = true
	if err := r.ProcessEnvironments(closed); err != nil {
		t.Fatal(err)
	}
	medium, _ = r.readEnvironment(all[2].c.ID, all[2].c.Version)
	if medium.State != "queued" {
		t.Fatalf("closing schedule did not requeue medium: %+v", medium)
	}
	releaseKey = "auto:env-release:" + mediumLease
	if _, err := p.DB.Exec(`UPDATE turns SET status='completed',started_ms=?,finished_ms=? WHERE request_key=?`, time.Now().UnixMilli(), time.Now().UnixMilli(), releaseKey); err != nil {
		t.Fatal(err)
	}
	if err := r.ProcessEnvironments(closed); err != nil {
		t.Fatal(err)
	}
	var remainingLeases int
	if err := p.DB.QueryRow(`SELECT count(*) FROM environment_leases WHERE state IN ('active','releasing')`).Scan(&remainingLeases); err != nil || remainingLeases != 0 {
		t.Fatalf("leases after closed cleanup=%d err=%v", remainingLeases, err)
	}
	medium, _ = r.readEnvironment(all[2].c.ID, all[2].c.Version)
	if medium.State != "queued" {
		t.Fatalf("closed scheduler changed queued state: %+v", medium)
	}
}

func TestSkeletonShowsPendingWithoutConsumingCapacity(t *testing.T) {
	r, p := openCollabRuntime(t, "auto")
	if err := r.RecordSkeleton("fixture", "sk-1", "Pending Case", "easy"); err != nil {
		t.Fatal(err)
	}
	if err := r.RecordSkeleton("fixture", "sk-1", "Pending Case Renamed", "easy"); err != nil {
		t.Fatal(err)
	}
	status, err := r.Status()
	if err != nil {
		t.Fatal(err)
	}
	items, _ := status["challenges"].([]map[string]any)
	found := false
	for _, item := range items {
		if item["task_state"] == "material_pending" {
			found = true
			c := item["challenge"].(project.Challenge)
			if c.Name != "Pending Case Renamed" || c.Version != 0 {
				t.Fatalf("pending item=%+v", item)
			}
		}
	}
	if !found {
		t.Fatal("skeleton was not shown in Status")
	}
	snap, err := r.AutoWorkSnapshot()
	if err != nil || snap.ActiveCount != 0 {
		t.Fatalf("skeleton consumed capacity: %+v err=%v", snap, err)
	}
	var discovered int
	if err := p.DB.QueryRow(`SELECT count(*) FROM events WHERE kind='challenge_discovered'`).Scan(&discovered); err != nil || discovered != 1 {
		t.Fatalf("challenge_discovered count=%d err=%v", discovered, err)
	}
	c := importCollabChallenge(t, r, "Pending Case Renamed", "sk-1")
	status, _ = r.Status()
	items, _ = status["challenges"].([]map[string]any)
	for _, item := range items {
		if item["task_state"] == "material_pending" {
			t.Fatal("skeleton remained after real challenge import")
		}
	}
	if got := r.difficultyFor(c.ID); got != "easy" {
		t.Fatalf("promoted difficulty=%q", got)
	}
}
