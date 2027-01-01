package project

import "testing"

func TestBothModesAllowMultipleFlagCandidates(t *testing.T) {
	for _, mode := range []string{"manual", "auto"} {
		t.Run(mode, func(t *testing.T) {
			p, err := Create(t.TempDir(), "multi-"+mode, mode)
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			challenge, _, err := p.Import(Input{Name: "multi", Source: "fixture", Description: "several flags"})
			if err != nil {
				t.Fatal(err)
			}
			session, err := p.NewSession(challenge.ID, "", "solver")
			if err != nil {
				t.Fatal(err)
			}
			first, _, err := p.ReportFlag(session.ID, "flag{one}")
			if err != nil {
				t.Fatal(err)
			}
			second, _, err := p.ReportFlag(session.ID, "flag{two}")
			if err != nil {
				t.Fatalf("second candidate after first: %v", err)
			}
			if err = p.SetFlagStatus(first.ID, "ACCEPTED", "accepted"); err != nil {
				t.Fatal(err)
			}
			third, _, err := p.ReportFlag(session.ID, "flag{three}")
			if err != nil {
				t.Fatalf("candidate after an accepted flag: %v", err)
			}
			if err = p.SetFlagStatus(second.ID, "ACCEPTED", "accepted"); err != nil {
				t.Fatal(err)
			}
			if err = p.SetFlagStatus(third.ID, "ACCEPTED", "accepted"); err != nil {
				t.Fatal(err)
			}
			current, err := p.CurrentFlagsFor(challenge.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(current) != 3 {
				t.Fatalf("current flags=%+v", current)
			}
			count, err := p.AcceptedFlagCount(challenge.ID, challenge.Version)
			if err != nil || count != 3 {
				t.Fatalf("accepted count=%d err=%v", count, err)
			}
			again, fresh, err := p.ReportFlag(session.ID, first.Value)
			if err != nil {
				t.Fatal(err)
			}
			if fresh || again.ID != first.ID || again.Status != "ACCEPTED" {
				t.Fatalf("accepted value was duplicated: %+v fresh=%v", again, fresh)
			}
		})
	}
}

func TestFlagProgressAndHintLedger(t *testing.T) {
	p, err := Create(t.TempDir(), "progress", "manual")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	challenge, _, err := p.Import(Input{Name: "progress", Source: "manual", Description: "flags"})
	if err != nil {
		t.Fatal(err)
	}
	progress, err := p.SetFlagProgress(FlagProgress{
		ChallengeID: challenge.ID, Version: challenge.Version,
		FlagCount: 2, CorrectFlagCount: 1,
	})
	if err != nil || progress.IsCompleted {
		t.Fatalf("partial progress=%+v err=%v", progress, err)
	}
	progress, err = p.SetFlagProgress(FlagProgress{
		ChallengeID: challenge.ID, Version: challenge.Version,
		FlagCount: 2, CorrectFlagCount: 2,
	})
	if err != nil || !progress.IsCompleted {
		t.Fatalf("complete progress=%+v err=%v", progress, err)
	}
	if err = p.SetHintLimit(challenge.ID, challenge.Version, 1); err != nil {
		t.Fatal(err)
	}
	if _, err = p.RecordHint(challenge.ID, challenge.Version, "narrow the format", "try this family"); err != nil {
		t.Fatal(err)
	}
	if _, err = p.RecordHint(challenge.ID, challenge.Version, "again", "blocked"); err == nil {
		t.Fatal("hint limit was not enforced")
	}
	limit, used, err := p.HintStatus(challenge.ID, challenge.Version)
	if err != nil || limit != 1 || used != 1 {
		t.Fatalf("hint status=%d/%d err=%v", used, limit, err)
	}
	records, err := p.HintRecords(challenge.ID, challenge.Version)
	if err != nil || len(records) != 1 || records[0].Result != "try this family" {
		t.Fatalf("hint records=%+v err=%v", records, err)
	}
}

func TestLegacyAutoProgressMigratesToGenericLedger(t *testing.T) {
	p, err := Create(t.TempDir(), "legacy", "auto")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	challenge, _, err := p.Import(Input{Name: "legacy", Source: "fixture", Description: "legacy"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.DB.Exec(`CREATE TABLE auto_progress(
 challenge_id TEXT PRIMARY KEY,version INTEGER NOT NULL,flag_count INTEGER NOT NULL DEFAULT 0,
 correct_flag_count INTEGER NOT NULL DEFAULT 0,cumulative_score INTEGER NOT NULL DEFAULT 0,total_score INTEGER NOT NULL DEFAULT 0,
 is_completed INTEGER NOT NULL DEFAULT 0,evidence TEXT NOT NULL DEFAULT '',updated_ms INTEGER NOT NULL);
CREATE TABLE auto_hints(id TEXT PRIMARY KEY,challenge_id TEXT NOT NULL,version INTEGER NOT NULL,reason TEXT NOT NULL,result TEXT NOT NULL,created_ms INTEGER NOT NULL);
CREATE TABLE auto_hint_policy(challenge_id TEXT PRIMARY KEY,version INTEGER NOT NULL,hint_limit INTEGER NOT NULL DEFAULT 0,updated_ms INTEGER NOT NULL);`); err != nil {
		t.Fatal(err)
	}
	if _, err = p.DB.Exec(`INSERT INTO auto_progress VALUES(?,?,2,1,10,30,0,'legacy',1)`, challenge.ID, challenge.Version); err != nil {
		t.Fatal(err)
	}
	if _, err = p.DB.Exec(`INSERT INTO auto_hints VALUES('h1',?,?,'reason','old hint',1)`, challenge.ID, challenge.Version); err != nil {
		t.Fatal(err)
	}
	if _, err = p.DB.Exec(`INSERT INTO auto_hint_policy VALUES(?,?,2,1)`, challenge.ID, challenge.Version); err != nil {
		t.Fatal(err)
	}
	if err = p.EnsureFlagProgress(); err != nil {
		t.Fatal(err)
	}
	progress, err := p.FlagProgress(challenge.ID, challenge.Version)
	if err != nil || progress.FlagCount != 2 || progress.CorrectFlagCount != 1 {
		t.Fatalf("migrated progress=%+v err=%v", progress, err)
	}
	limit, used, err := p.HintStatus(challenge.ID, challenge.Version)
	if err != nil || limit != 2 || used != 1 {
		t.Fatalf("migrated hints=%d/%d err=%v", used, limit, err)
	}
}
