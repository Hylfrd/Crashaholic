package tui

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Hylfrd/Crashaholic/internal/autonomy"
	"github.com/Hylfrd/Crashaholic/internal/project"
)

func TestAutoSnapshotBuildsPreviewableTopics(t *testing.T) {
	encoded, err := json.Marshal(map[string]any{
		"project": project.Info{ID: "p", Name: "evaluation", Mode: "auto", MainID: "main-auto"},
		"auto": autonomy.Status{
			Provider: "tsecbench", Phase: "running", Score: 50,
			TotalPossibleScore: 300, CorrectFlags: 1, TotalFlags: 4,
			ActiveEnvironments: 1, RunningWorkers: 1,
		},
		"challenges": []autonomy.ChallengeProgress{{
			ExternalID: "web-01", Name: "Web 01", Difficulty: "medium",
			CumulativeScore: 50, TotalScore: 100, FlagCount: 2, CorrectFlagCount: 1,
			CompletionRule: "provider", HintLimit: 2, HintsUsed: 1,
			ContainerStatus: "available", Addresses: []string{"10.0.0.5:8080"},
		}},
		"sessions": []autonomy.SessionRecord{
			{ID: "main-auto", Role: "main", Status: "idle"},
			{ID: "solver-1", Role: "solver", ChallengeID: "web-01", Status: "running"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	view, err := autoSnapshot(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if view.Auto == nil || view.Auto.Score != 50 || view.Auto.CorrectFlags != 1 {
		t.Fatalf("auto board = %+v", view.Auto)
	}
	if len(view.Topics) != 2 || view.Topics[0].Sessions[0].ID != "main-auto" {
		t.Fatalf("topics = %+v", view.Topics)
	}
	challenge := view.Topics[1]
	if challenge.Auto == nil || challenge.Auto.CorrectFlagCount != 1 || challenge.Auto.FlagCount != 2 ||
		challenge.Auto.HintLimit != 2 || challenge.Auto.HintsUsed != 1 || challenge.TaskState != "running" {
		t.Fatalf("auto challenge = %+v", challenge)
	}
	if flag, _ := flagState(challenge); flag != "已解 1/2" {
		t.Fatalf("flag state = %q", flag)
	}
	parts := stage(challenge)
	if len(parts) != 1 || !strings.Contains(parts[0].text, "Solver × 1") {
		t.Fatalf("stage = %+v", parts)
	}
}

func TestAutoTopicUsesMultiFlagAndHintCopy(t *testing.T) {
	topic := topic{Auto: &autoTopic{
		CompletionRule: "provider", FlagCount: 3, CorrectFlagCount: 1,
		Score: 40, TotalScore: 200, HintLimit: 2, HintsUsed: 1,
		ContainerStatus: "available", Addresses: []string{"127.0.0.1:8080"},
	}}
	if got, _ := flagState(topic); got != "已解 1/3" {
		t.Fatalf("flag state = %q", got)
	}
	if got, _ := reportState(topic); got != "未启用" {
		t.Fatalf("auto report should be disabled, got %q", got)
	}
}
