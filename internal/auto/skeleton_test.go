package auto

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/project"
)

func TestCoordinatorRecordsVisibleSkeletonAndDifficultyBeforeAdmission(t *testing.T) {
	cfg := eventStreamFixture(t)
	mainStarted := make(chan struct{}, 1)
	r, p := openAutoRuntime(t, cfg, func(ctx context.Context, _ agent.Config, turn agent.LocalTurn) (string, error) {
		if turn.Role == "main" {
			select {
			case mainStarted <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return "", ctx.Err()
		}
		return "ok", nil
	})
	coordinator, err := New(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(coordinator.Close)
	if _, err := coordinator.SetMaxActive(1); err != nil {
		t.Fatal(err)
	}
	coordinator.Start()

	const externalID = "case-skeleton"
	event := contest.PlatformEvent{
		ID:         "event-" + externalID,
		Type:       "adapter.arbitrary_type",
		Route:      "auto_admit",
		OccurredAt: time.Now(),
		Subject:    &contest.EventSubject{Kind: "challenge", ID: externalID, Name: "Skeleton Case"},
		Data:       map[string]any{"difficulty": "easy"},
	}
	payload, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DB.Exec(`INSERT INTO platform_events(
 server,event_id,type,route,challenge_external_id,occurred_ms,ingested_ms,payload)
 VALUES('fixture',?,?,?,?,?,?,?)`, event.ID, event.Type, event.Route, externalID,
		event.OccurredAt.UnixMilli(), time.Now().UnixMilli(), string(payload)); err != nil {
		t.Fatal(err)
	}

	// The skeleton belongs to display/intake only: it must appear immediately
	// while auto_seen remains reserved/backlog and no real challenge exists.
	waitAuto(t, "visible intake skeleton", func() bool {
		var name, difficulty, seen string
		if err := p.DB.QueryRow(`SELECT name,difficulty FROM challenge_skeletons
 WHERE server='fixture' AND external_id=?`, externalID).Scan(&name, &difficulty); err != nil {
			return false
		}
		_ = p.DB.QueryRow(`SELECT difficulty FROM auto_seen WHERE server='fixture' AND external_id=?`, externalID).Scan(&seen)
		return name == "Skeleton Case" && difficulty == "easy" && seen == "easy"
	})
	var challenges int
	if err := p.DB.QueryRow(`SELECT count(*) FROM challenges WHERE source='fixture' AND external_id=?`, externalID).Scan(&challenges); err != nil {
		t.Fatal(err)
	}
	if challenges != 0 {
		t.Fatalf("display skeleton created %d real challenge rows before material registration", challenges)
	}
	select {
	case <-mainStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("Main admission turn did not start")
	}
}

func TestCoordinatorDrivesEnvironmentSchedulerEasyFirst(t *testing.T) {
	cfg := eventStreamFixture(t)
	mainStarted := make(chan string, 4)
	r, p := openAutoRuntime(t, cfg, func(_ context.Context, _ agent.Config, turn agent.LocalTurn) (string, error) {
		if turn.Role == "main" {
			mainStarted <- turn.Message
		}
		return "ok", nil
	})
	now := time.Now().UnixMilli()
	for _, item := range []struct {
		id, name string
		priority int
	}{{"env-hard", "Hard Case", 3}, {"env-easy", "Easy Case", 1}} {
		c, _, err := p.Import(project.Input{Name: item.name, Source: "fixture", ExternalID: item.id, Description: item.name})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.DB.Exec("INSERT OR IGNORE INTO challenge_control(challenge_id) VALUES(?)", c.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := p.DB.Exec(`INSERT INTO challenge_environment
 (challenge_id,version,expected,state,reason,priority,updated_ms) VALUES(?,?,1,'queued','needs container',?,?)`,
			c.ID, c.Version, item.priority, now); err != nil {
			t.Fatal(err)
		}
	}
	coordinator, err := New(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(coordinator.Close)
	coordinator.Start()

	waitAuto(t, "environment lease allocated", func() bool {
		var leases, starting int
		_ = p.DB.QueryRow("SELECT count(*) FROM environment_leases WHERE state='active'").Scan(&leases)
		_ = p.DB.QueryRow("SELECT count(*) FROM challenge_environment WHERE state='starting'").Scan(&starting)
		return leases == 1 && starting == 1
	})
	var selected string
	if err := p.DB.QueryRow(`SELECT c.external_id FROM challenge_environment e JOIN challenges c ON c.id=e.challenge_id
 WHERE e.state='starting'`).Scan(&selected); err != nil {
		t.Fatal(err)
	}
	if selected != "env-easy" {
		t.Fatalf("environment scheduler started %q, want easy challenge first", selected)
	}
	select {
	case message := <-mainStarted:
		if !strings.Contains(message, "env-easy") || !strings.Contains(message, "环境调度租约") {
			t.Fatalf("unexpected environment start turn: %s", message)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Main did not receive the environment start turn")
	}
}
