package autonomy

import (
	"strings"
	"testing"
)

func TestAutonomyMainPromptAllowsAutonomousHintDecision(t *testing.T) {
	prompt := autonomyMainPrompt()
	for _, want := range []string{
		"最大化预期得分",
		"操作员可以在 TUI 中观察",
		"不要停下来等待确认",
		"自主决定",
		"redeem_hint",
		"带成本的自主决策",
		"操作员可能",
		"一个正确 Flag 只表示部分进度",
		"complete=true",
		"不要伪造",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("AutoMain prompt missing %q", want)
		}
	}
}

func TestAutonomySolverPromptIsBoundedAndCannotUseProviderActions(t *testing.T) {
	prompt := autonomySolverPrompt(ChallengeProgress{
		ExternalID: "web-01", Name: "Example", Description: "solve me", Difficulty: "easy",
		FlagCount: 2, CorrectFlagCount: 1, CompletionRule: "provider",
	}, EnvironmentState{State: "ready", Addresses: []string{"10.0.0.5:8080"}})
	for _, want := range []string{
		"只负责一个明确分配",
		"external_id: web-01",
		"10.0.0.5:8080",
		"report_flag",
		"不代表平台已经通过",
		"不负责兑换 Hint",
		"也不要尝试通过 HTTP/SDK 绕过",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("Solver prompt missing %q", want)
		}
	}
}
