package project

import "testing"

func TestAutoModeAcceptsProgressAcrossMultipleAcceptedFlags(t *testing.T) {
	p, err := Create(t.TempDir(), "multi", "auto")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	challenge, _, err := p.Import(Input{Name: "multi", Source: "manual", Description: "two flags"})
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
	if err = p.SetFlagStatus(first.ID, "ACCEPTED", "first"); err != nil {
		t.Fatal(err)
	}
	second, _, err := p.ReportFlag(session.ID, "flag{two}")
	if err != nil {
		t.Fatalf("second candidate was blocked after an accepted flag: %v", err)
	}
	if err = p.SetFlagStatus(second.ID, "ACCEPTED", "second"); err != nil {
		t.Fatal(err)
	}
	count, err := p.AutoAcceptedFlagCount(challenge.ID, challenge.Version)
	if err != nil || count != 2 {
		t.Fatalf("accepted count = %d, %v", count, err)
	}
}

func TestAutoProgressAndHintLedger(t *testing.T) {
	p, err := Create(t.TempDir(), "progress", "auto")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	challenge, _, err := p.Import(Input{Name: "progress", Source: "manual", Description: "flags"})
	if err != nil {
		t.Fatal(err)
	}
	progress, err := p.SetAutoProgress(AutoProgress{
		ChallengeID: challenge.ID, Version: challenge.Version,
		FlagCount: 2, CorrectFlagCount: 1,
	})
	if err != nil || progress.IsCompleted {
		t.Fatalf("partial progress = %+v, %v", progress, err)
	}
	if err = p.SetAutoHintLimit(challenge.ID, challenge.Version, 1); err != nil {
		t.Fatal(err)
	}
	if _, err = p.RecordAutoHint(challenge.ID, challenge.Version, "narrow the format", "try this family"); err != nil {
		t.Fatal(err)
	}
	if _, err = p.RecordAutoHint(challenge.ID, challenge.Version, "again", "blocked"); err == nil {
		t.Fatal("hint limit was not enforced")
	}
	limit, used, err := p.AutoHintStatus(challenge.ID, challenge.Version)
	if err != nil || limit != 1 || used != 1 {
		t.Fatalf("hint status = %d/%d, %v", used, limit, err)
	}
}
