package runtime

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

// TestLiveHelperModels is an opt-in end-to-end smoke test against the real
// configured sub2api profiles. It uses an isolated temporary project while
// reading configuration and credentials from the existing WSL data root.
func TestLiveHelperModels(t *testing.T) {
	if os.Getenv("CTFAGENT_LIVE_HELPERS") != "1" {
		t.Skip("set CTFAGENT_LIVE_HELPERS=1 to call configured GPT/Gemini models")
	}
	root := os.Getenv("CTFAGENT_LIVE_ROOT")
	if root == "" {
		root = "/home/hylfrd/ctfagent"
	}
	cfg, err := settings.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{helperGPTHelper, helperGeminiHelper} {
		configured, ok := cfg.Agents[role]
		if !ok || !configured.IsEnabled() || configured.Model == "" {
			t.Fatalf("%s is not configured and enabled: %+v", role, configured)
		}
		t.Logf("%s model=%s effort=%s", role, configured.Model, configured.Effort)
	}

	p, err := project.Create(t.TempDir(), "helper-live-smoke", "manual")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	run := func(ctx context.Context, cfg agent.Config, turn agent.LocalTurn) (string, error) {
		if !isHelperRole(turn.Role) {
			return "smoke caller acknowledged", nil
		}
		return agent.RunLocal(ctx, cfg, turn)
	}
	r, err := OpenPaused(t.Context(), p, cfg, run)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	challenge, _, err := r.Import(project.Input{
		Name: "helper-live-smoke", Category: "misc",
		Description: "临时端到端测试项目，不属于用户现有数据。",
	})
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := r.P.Sessions(challenge.ID)
	if err != nil {
		t.Fatal(err)
	}
	var triage project.Session
	for _, session := range sessions {
		if session.Role == "triage" {
			triage = session
			break
		}
	}
	if triage.ID == "" {
		t.Fatal("temporary project has no triage session")
	}
	// This smoke test wants model traffic only from the two helpers.
	if _, err = r.P.DB.Exec(`UPDATE turns SET status='cancelled',result='live helper fixture',finished_ms=?
 WHERE session_id=? AND status='queued'`, time.Now().UnixMilli(), triage.ID); err != nil {
		t.Fatal(err)
	}
	caller, err := r.P.NewSession(challenge.ID, triage.ID, "solver")
	if err != nil {
		t.Fatal(err)
	}
	gptTask := "这是能力测试，不要调用工具。把十六进制字节 68 65 6c 6c 6f 按 ASCII 解码，答案只写解码后的英文单词。"
	geminiTask := "这是世界知识能力测试，不要调用工具。罗塞塔石碑上除了古埃及圣书体，另外两种文字是什么？请用一句中文列出。"
	if got, err := r.AskHelper(caller.ID, helperGPTHelper, gptTask); err != nil || got["status"] != "queued" {
		t.Fatalf("queue GPT helper: %+v err=%v", got, err)
	}
	if got, err := r.AskHelper(caller.ID, helperGeminiHelper, geminiTask); err != nil || got["status"] != "queued" {
		t.Fatalf("queue Gemini helper: %+v err=%v", got, err)
	}
	if err := r.PauseFromUI(false); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(4 * time.Minute)
	for {
		var finished int
		if err := r.P.DB.QueryRow(`SELECT count(*) FROM helper_calls
 WHERE status IN ('completed','policy_refused','failed','cancelled','interrupted')`).Scan(&finished); err != nil {
			t.Fatal(err)
		}
		if finished == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for real helper responses; finished=%d", finished)
		}
		time.Sleep(250 * time.Millisecond)
	}

	rows, err := r.P.DB.Query(`SELECT h.helper_role,h.status,t.result
 FROM helper_calls h JOIN turns t ON t.id=h.turn_id ORDER BY h.helper_role`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	answers := map[string]string{}
	for rows.Next() {
		var role, status, result string
		if err := rows.Scan(&role, &status, &result); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s status=%s result=%q", role, status, result)
		if status != "completed" {
			t.Errorf("%s did not complete: %s", role, status)
		}
		if strings.TrimSpace(result) == "" {
			t.Errorf("%s returned an empty answer", role)
		}
		answers[role] = result
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(answers[helperGPTHelper]), "hello") {
		t.Errorf("GPT helper did not decode the ASCII test: %q", answers[helperGPTHelper])
	}
	gemini := answers[helperGeminiHelper]
	if !strings.Contains(gemini, "世俗") || !strings.Contains(gemini, "希腊") {
		t.Errorf("Gemini helper did not list the expected scripts: %q", gemini)
	}
	var gptSessions, geminiSessions, replies int
	if err := r.P.DB.QueryRow(`SELECT
 (SELECT count(*) FROM sessions WHERE challenge_id=? AND role='gpt_helper'),
 (SELECT count(*) FROM sessions WHERE challenge_id=? AND role='gemini_helper'),
 (SELECT count(*) FROM turns WHERE session_id=? AND message LIKE '%Helper 返回%')`,
		challenge.ID, challenge.ID, caller.ID).Scan(&gptSessions, &geminiSessions, &replies); err != nil {
		t.Fatal(err)
	}
	if gptSessions != 1 || geminiSessions != 1 || replies != 2 {
		t.Fatalf("shared routing check: gpt=%d gemini=%d caller replies=%d", gptSessions, geminiSessions, replies)
	}
}
