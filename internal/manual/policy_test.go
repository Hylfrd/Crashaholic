package manual

import (
	"testing"

	"github.com/Hylfrd/Crashaholic/internal/project"
)

func TestManualCompletionRequiresProgressOrExplicitCompletion(t *testing.T) {
	r := &Runtime{}
	if r.Completed(nil, &project.FlagProgress{FlagCount: 2, CorrectFlagCount: 1}, 1) {
		t.Fatal("one accepted flag completed a two-flag challenge")
	}
	if !r.Completed(nil, &project.FlagProgress{FlagCount: 2, CorrectFlagCount: 2}, 0) {
		t.Fatal("all accepted flags did not complete the challenge")
	}
	if !r.Completed(nil, &project.FlagProgress{IsCompleted: true}, 0) {
		t.Fatal("explicit completion was ignored")
	}
}

func TestManualWaitingStatusIncludesDeliveredCandidate(t *testing.T) {
	r := &Runtime{}
	flags := []project.Flag{{Status: "DELIVERED"}}
	if got := r.WaitingStatus(nil, flags); got != "DELIVERED" {
		t.Fatalf("WaitingStatus() = %q, want DELIVERED", got)
	}
	flags = []project.Flag{{Status: "REJECTED"}}
	if got := r.WaitingStatus(nil, flags); got != "REJECTED" {
		t.Fatalf("WaitingStatus() = %q, want REJECTED", got)
	}
}

func TestManualInstructionsAreOwnedByManualRuntime(t *testing.T) {
	r := &Runtime{}
	if r.Mode() != "manual" {
		t.Fatalf("Mode() = %q", r.Mode())
	}
	if r.MainInstructions(nil, project.Session{}) == "" || r.MemberInstructions(nil, project.Session{}) == "" {
		t.Fatal("manual instructions are empty")
	}
}
