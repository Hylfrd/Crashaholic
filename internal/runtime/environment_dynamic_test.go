package runtime

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func TestExistingEnvironmentPolicyMigratesBeforeBootstrapInsert(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, err := project.Create(cfg.Root, "old-environment-policy", "auto")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	if _, err := p.DB.Exec(`CREATE TABLE environment_policy(
 id INTEGER PRIMARY KEY CHECK(id=1),
 max_environments INTEGER NOT NULL DEFAULT 0,
 lease_ms INTEGER NOT NULL DEFAULT 0,
 updated_ms INTEGER NOT NULL DEFAULT 0);
INSERT INTO environment_policy VALUES(1,2,90000,7)`); err != nil {
		t.Fatal(err)
	}
	r, err := OpenPaused(t.Context(), p, cfg, nil)
	if err != nil {
		t.Fatalf("opening an existing pre-first-round database failed: %v", err)
	}
	t.Cleanup(r.Close)
	maxEnv, leaseMS, firstRoundMS, err := r.EnvironmentPolicySettings()
	if err != nil {
		t.Fatal(err)
	}
	if maxEnv != 2 || leaseMS != 90000 || firstRoundMS != 0 {
		t.Fatalf("migrated policy=%d/%d/%d", maxEnv, leaseMS, firstRoundMS)
	}
}

func prepareDynamicEnvironment(t *testing.T, r *Engine, p *project.Project, firstRound time.Duration, end time.Time) (project.Challenge, string, int64) {
	t.Helper()
	if err := r.ConfigureEnvironmentPolicySettings(3, 0, firstRound.Milliseconds()); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	if _, err := p.DB.Exec(`UPDATE options SET server='fixture',paused=0,manual_start=1,start_ms=?,end_ms=? WHERE id=1`,
		now-60_000, end.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	c := importCollabChallenge(t, r, "dynamic-case", "dynamic-case")
	triage := triageFor(t, r, c.ID)
	if _, err := r.RequestEnvironment(triage.ID, "dynamic test", "ready to solve", "fixture"); err != nil {
		t.Fatal(err)
	}
	allocated, err := r.AllocateEnvironment("fixture", c.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	leaseID, _ := allocated["lease_id"].(string)
	if leaseID == "" {
		t.Fatalf("allocation did not return a lease: %+v", allocated)
	}
	in, err := p.Input(c.ID)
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
	var until int64
	if err := p.DB.QueryRow(`SELECT lease_until_ms FROM environment_leases WHERE id=?`, leaseID).Scan(&until); err != nil {
		t.Fatal(err)
	}
	return updated, leaseID, until
}

func TestDynamicEnvironmentFirstRoundExpiresIntoCalculatedSecondRound(t *testing.T) {
	r, p := openCollabRuntime(t, "auto")
	target, firstLease, _ := prepareDynamicEnvironment(t, r, p, 15*time.Minute, time.Now().Add(40*time.Minute))
	var round, ready int
	var budget, until int64
	if err := p.DB.QueryRow(`SELECT round,lease_ready,budget_ms,lease_until_ms FROM environment_leases WHERE id=?`, firstLease).
		Scan(&round, &ready, &budget, &until); err != nil {
		t.Fatal(err)
	}
	if round != 1 || ready != 1 || budget != (15*time.Minute).Milliseconds() {
		t.Fatalf("first lease round=%d ready=%d budget=%d", round, ready, budget)
	}
	if left := time.Until(time.UnixMilli(until)); left < 14*time.Minute || left > 15*time.Minute+5*time.Second {
		t.Fatalf("first-round deadline remaining=%s", left)
	}
	// Three more unfinished challenges make ceil(4/3)=2 waves. With about
	// 40 minutes left, the second-round slice must be about 20 minutes rather
	// than the fixed 15-minute first-round budget.
	active := []string{target.ID}
	for i := 0; i < 3; i++ {
		c := importCollabChallenge(t, r, "remaining-"+string(rune('a'+i)), "remaining-"+string(rune('a'+i)))
		active = append(active, c.ID)
	}
	snapshot := AutoWorkSnapshot{Mode: "auto", InWindow: true, Server: "fixture", ActiveChallengeIDs: active}
	if _, err := p.DB.Exec(`UPDATE environment_leases SET lease_until_ms=? WHERE id=?`, time.Now().Add(-time.Second).UnixMilli(), firstLease); err != nil {
		t.Fatal(err)
	}
	if err := r.ProcessEnvironments(snapshot); err != nil {
		t.Fatal(err)
	}
	var leaseState, envState string
	if err := p.DB.QueryRow(`SELECT state FROM environment_leases WHERE id=?`, firstLease).Scan(&leaseState); err != nil {
		t.Fatal(err)
	}
	env, err := r.readEnvironment(target.ID, target.Version)
	if err != nil {
		t.Fatal(err)
	}
	envState = env.State
	if leaseState != "releasing" || envState != "queued" {
		t.Fatalf("expired first round lease=%s environment=%s", leaseState, envState)
	}
	releaseKey := "auto:env-release:" + firstLease
	now := time.Now().UnixMilli()
	if _, err := p.DB.Exec(`UPDATE turns SET status='completed',started_ms=?,finished_ms=? WHERE request_key=?`, now, now, releaseKey); err != nil {
		t.Fatal(err)
	}
	if err := r.ProcessEnvironments(snapshot); err != nil {
		t.Fatal(err)
	}
	if err := p.DB.QueryRow(`SELECT state FROM environment_leases WHERE id=?`, firstLease).Scan(&leaseState); err != nil {
		t.Fatal(err)
	}
	if leaseState != "released" {
		t.Fatalf("first lease cleanup state=%s", leaseState)
	}
	allocated, err := r.AllocateEnvironment("fixture", target.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	secondLease, _ := allocated["lease_id"].(string)
	if secondLease == "" {
		t.Fatalf("second allocation did not return a lease: %+v", allocated)
	}
	if err := p.DB.QueryRow(`SELECT round,lease_ready,budget_ms FROM environment_leases WHERE id=?`, secondLease).
		Scan(&round, &ready, &budget); err != nil {
		t.Fatal(err)
	}
	if round != 2 || ready != 0 {
		t.Fatalf("second lease round=%d ready=%d", round, ready)
	}
	if budget < (19*time.Minute).Milliseconds() || budget > (21*time.Minute).Milliseconds() {
		t.Fatalf("second-round dynamic budget=%s, want about 20m", time.Duration(budget)*time.Millisecond)
	}
}

func TestDynamicEnvironmentEvidenceExtensionIsOnceAndBounded(t *testing.T) {
	r, p := openCollabRuntime(t, "auto")
	c, leaseID, _ := prepareDynamicEnvironment(t, r, p, 15*time.Minute, time.Now().Add(time.Hour))
	triage := triageFor(t, r, c.ID)
	command, err := p.NewSession(c.ID, triage.ID, "command")
	if err != nil {
		t.Fatal(err)
	}
	early := time.Now().Add(4 * time.Minute).UnixMilli()
	if _, err := p.DB.Exec(`UPDATE environment_leases SET lease_until_ms=? WHERE id=?`, early, leaseID); err != nil {
		t.Fatal(err)
	}
	got, err := r.RequestContainerExtension(command.ID, 120, "登录态与 PoC 已验证", "只差最后一次回显确认", "shared/report.md")
	if err != nil {
		t.Fatal(err)
	}
	if got["status"] != "rejected" {
		t.Fatalf("early extension=%+v", got)
	}
	// In the final three minutes ProcessEnvironments emits exactly one
	// checkpoint; the host then approves one bounded extension.
	near := time.Now().Add(2 * time.Minute).UnixMilli()
	if _, err := p.DB.Exec(`UPDATE environment_leases SET lease_until_ms=?,checkpoint_ms=0 WHERE id=?`, near, leaseID); err != nil {
		t.Fatal(err)
	}
	if err := r.ProcessEnvironments(AutoWorkSnapshot{Mode: "auto", InWindow: true, Server: "fixture", ActiveChallengeIDs: []string{c.ID}}); err != nil {
		t.Fatal(err)
	}
	var checkpoints int
	if err := p.DB.QueryRow(`SELECT count(*) FROM turns WHERE session_id=? AND request_key=?`,
		command.ID, "auto:env-checkpoint:"+leaseID).Scan(&checkpoints); err != nil {
		t.Fatal(err)
	}
	if checkpoints != 1 {
		t.Fatalf("checkpoint turns=%d", checkpoints)
	}
	got, err = r.RequestContainerExtension(command.ID, 120, "已拿到后台 token，并完成两步验证", "只差一次 /api/export 回显确认", "artifact:fixture")
	if err != nil {
		t.Fatal(err)
	}
	if got["status"] != "approved" {
		t.Fatalf("extension was not approved: %+v", got)
	}
	var extension, until int64
	if err := p.DB.QueryRow(`SELECT extension_ms,lease_until_ms FROM environment_leases WHERE id=?`, leaseID).Scan(&extension, &until); err != nil {
		t.Fatal(err)
	}
	if extension != 120_000 || until != near+120_000 {
		t.Fatalf("extension=%d until=%d near=%d", extension, until, near)
	}
	again, err := r.RequestContainerExtension(command.ID, 60, "再次请求", "继续验证", "")
	if err != nil {
		t.Fatal(err)
	}
	if again["status"] != "rejected" || !strings.Contains(again["reason"].(string), "最多一次") {
		t.Fatalf("second extension=%+v", again)
	}
	var emitted int
	if err := p.DB.QueryRow(`SELECT count(*) FROM events WHERE kind='challenge_environment_extended' AND challenge_id=?`, c.ID).Scan(&emitted); err != nil {
		t.Fatal(err)
	}
	if emitted != 1 {
		t.Fatalf("extension events=%d", emitted)
	}
}

func TestEnvironmentReviewDoesNotWakeMainWhileBoardIsFull(t *testing.T) {
	r, p := openCollabRuntime(t, "auto")
	if _, err := p.DB.Exec(`UPDATE environment_policy SET max_environments=1,lease_ms=0,first_round_ms=0 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := p.DB.Exec(`UPDATE options SET server='fixture',paused=0,manual_start=1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	first := importCollabChallenge(t, r, "review-first", "review-first")
	second := importCollabChallenge(t, r, "review-second", "review-second")
	if _, err := r.RequestEnvironment(triageFor(t, r, first.ID).ID, "need slot", "ready", "fixture"); err != nil {
		t.Fatal(err)
	}
	secondTriage := triageFor(t, r, second.ID)
	if _, err := r.RequestEnvironment(secondTriage.ID, "need slot", "ready", "fixture"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.AllocateEnvironment("fixture", first.ID, ""); err != nil {
		t.Fatal(err)
	}
	snapshot := AutoWorkSnapshot{Mode: "auto", InWindow: true, Server: "fixture", ActiveChallengeIDs: []string{first.ID, second.ID}}
	if err := r.ProcessEnvironments(snapshot); err != nil {
		t.Fatal(err)
	}
	if _, err := r.RequestEnvironmentReady(secondTriage.ID, "", "", "", true); err != nil {
		t.Fatal(err)
	}
	if err := r.ProcessEnvironments(snapshot); err != nil {
		t.Fatal(err)
	}
	reviewCount := func() int {
		t.Helper()
		var n int
		if err := p.DB.QueryRow(`SELECT count(*) FROM turns WHERE request_key LIKE 'auto:env-review:%'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := reviewCount(); got != 0 {
		t.Fatalf("full board enqueued %d Main review turn(s)", got)
	}

	if _, err := r.ReleaseEnvironment("fixture", first.ID, "test slot handoff"); err != nil {
		t.Fatal(err)
	}
	var leaseID string
	if err := p.DB.QueryRow(`SELECT id FROM environment_leases WHERE challenge_id=? AND state='releasing'`, first.ID).Scan(&leaseID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	if _, err := p.DB.Exec(`UPDATE turns SET status='completed',started_ms=?,finished_ms=? WHERE request_key=?`,
		now, now, "auto:env-release:"+leaseID); err != nil {
		t.Fatal(err)
	}
	if err := r.ProcessEnvironments(snapshot); err != nil {
		t.Fatal(err)
	}
	if got := reviewCount(); got != 1 {
		t.Fatalf("available slot produced %d review turns, want 1", got)
	}
}
