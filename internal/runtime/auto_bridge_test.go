package runtime

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func seedChallengeTurnState(t *testing.T, r *Runtime, externalID, status string) project.Challenge {
	t.Helper()
	c, _, err := r.P.Import(project.Input{
		Name: externalID, Source: "fixture", ExternalID: externalID, Description: externalID,
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	sessionID := "triage-" + externalID
	if _, err := r.P.DB.Exec("INSERT INTO challenge_control(challenge_id) VALUES(?)", c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.P.DB.Exec(`INSERT INTO sessions(id,role,parent_id,challenge_id,version)
 VALUES(?,'triage',NULL,?,?)`, sessionID, c.ID, c.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := r.P.DB.Exec(`INSERT INTO turns(session_id,message,status,result,queued_ms,started_ms,finished_ms,request_key)
 VALUES(?,'fixture',?,'fixture',?,?,?,?)`, sessionID, status, now, now, now, "fixture:"+externalID); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAutoWorkSnapshotDoesNotCountBlockedChallenge(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, err := project.Create(cfg.Root, "auto-capacity", "auto")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	r, err := OpenPaused(t.Context(), p, cfg, func(context.Context, agent.Config, agent.LocalTurn) (string, error) {
		return "", fmt.Errorf("paused test runtime unexpectedly ran a turn")
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)

	blocked := seedChallengeTurnState(t, r, "blocked", "blocked")
	waiting := seedChallengeTurnState(t, r, "waiting", "waiting")
	environment := seedChallengeTurnState(t, r, "environment", "completed")
	if _, err := p.DB.Exec("UPDATE challenge_control SET reason=? WHERE challenge_id=?", ReasonWaitingEnvironment, environment.ID); err != nil {
		t.Fatal(err)
	}

	snapshot, err := r.AutoWorkSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.ActiveCount != 2 || len(snapshot.ActiveChallengeIDs) != 2 ||
		snapshot.ActiveChallengeIDs[0] != waiting.ID || snapshot.ActiveChallengeIDs[1] != environment.ID {
		t.Fatalf("blocked task consumed capacity or waiting task was dropped: %+v", snapshot)
	}
	for _, id := range snapshot.ActiveChallengeIDs {
		if id == blocked.ID {
			t.Fatal("blocked challenge remained in active challenge IDs")
		}
	}
}
