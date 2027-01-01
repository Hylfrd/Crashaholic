package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func scheduleRuntime(t *testing.T, mode string, run Runner) (*Runtime, settings.Config) {
	t.Helper()
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var message struct {
			ID     *int64 `json:"id"`
			Method string `json:"method"`
		}
		if json.NewDecoder(req.Body).Decode(&message) != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if message.ID == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		result := any(map[string]any{"protocolVersion": "2025-06-18"})
		if message.Method == "tools/list" {
			result = map[string]any{"tools": []any{}}
		}
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":%s}`, *message.ID, marshal(result))
	}))
	t.Cleanup(server.Close)
	cfg.Servers["fixture"] = contest.Config{URL: server.URL}
	cfg.Providers["fixture"] = settings.Provider{Protocol: "openai", BaseURL: "http://127.0.0.1:1/v1"}
	cfg.Models["default"] = settings.Model{ProviderID: "fixture", Name: "fixture"}
	p, err := project.Create(cfg.Root, "schedule-"+mode, mode)
	if err != nil {
		t.Fatal(err)
	}
	if run == nil {
		run = func(context.Context, agent.Config, agent.LocalTurn) (string, error) { return "ok", nil }
	}
	r, err := Open(t.Context(), p, cfg, run)
	if err != nil {
		_ = p.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		r.Close()
		_ = p.Close()
	})
	return r, cfg
}

func TestAutomaticScheduleTimeWindowAndOverrides(t *testing.T) {
	now := time.Now().UnixMilli()
	o := Options{Server: "fixture", Start: now - 60_000, End: now + 60_000}
	if !o.InWindow("auto") {
		t.Fatal("current time window did not open automatically")
	}
	o.Paused = true
	if o.InWindow("auto") {
		t.Fatal("manual close did not override the active time window")
	}
	o.Paused = false
	o.Start, o.End = now+60_000, now+120_000
	if o.InWindow("auto") {
		t.Fatal("future window opened early without a manual override")
	}
	o.ManualStart = true
	if !o.InWindow("auto") {
		t.Fatal("manual early start did not override the future window")
	}
	o.Start, o.End = now-120_000, now-60_000
	if o.InWindow("auto") {
		t.Fatal("manual early start survived the schedule end")
	}
}

func TestUnscheduledAutomaticProjectStartsManually(t *testing.T) {
	r, _ := scheduleRuntime(t, "auto", nil)
	if err := r.Configure("fixture", "", "", nil); err != nil {
		t.Fatal(err)
	}
	o, err := r.Options()
	if err != nil {
		t.Fatal(err)
	}
	if !o.Unscheduled() || !o.Paused || o.InWindow("auto") {
		t.Fatalf("unscheduled project should begin closed: %+v", o)
	}
	if err := r.TogglePause(); err != nil {
		t.Fatal(err)
	}
	o, _ = r.Options()
	if o.Paused || !o.ManualStart || !o.InWindow("auto") || !r.windowOpen {
		t.Fatalf("manual start did not open unscheduled project: %+v open=%t", o, r.windowOpen)
	}
	if err := r.TogglePause(); err != nil {
		t.Fatal(err)
	}
	o, _ = r.Options()
	if !o.Paused || o.ManualStart || o.InWindow("auto") || r.windowOpen {
		t.Fatalf("manual close did not stop unscheduled project: %+v open=%t", o, r.windowOpen)
	}
}

func TestAutomaticProjectPTakesOverClockOnlyUntilManualClose(t *testing.T) {
	r, _ := scheduleRuntime(t, "auto", nil)
	if err := r.Configure("fixture", "", "", nil); err != nil {
		t.Fatal(err)
	}
	start := time.Now().Add(2 * time.Hour)
	end := start.Add(time.Hour)
	if err := r.Schedule(start.Format(time.RFC3339), end.Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	o, err := r.Options()
	if err != nil {
		t.Fatal(err)
	}
	if o.Paused || o.ManualStart || o.InWindow("auto") {
		t.Fatalf("future schedule should wait for its clock: %+v", o)
	}
	if err := r.TogglePause(); err != nil {
		t.Fatal(err)
	}
	o, _ = r.Options()
	if o.Paused || !o.ManualStart || !o.InWindow("auto") || !r.windowOpen {
		t.Fatalf("P did not start the future schedule early: %+v open=%t", o, r.windowOpen)
	}
	if err := r.TogglePause(); err != nil {
		t.Fatal(err)
	}
	o, _ = r.Options()
	if !o.Paused || o.ManualStart || o.InWindow("auto") || r.windowOpen {
		t.Fatalf("P did not close the active manual schedule: %+v open=%t", o, r.windowOpen)
	}
	if err := r.TogglePause(); err != nil {
		t.Fatal(err)
	}
	o, _ = r.Options()
	if !o.InWindow("auto") {
		t.Fatalf("second P did not re-open the manual schedule: %+v", o)
	}

	if err := r.Schedule(time.Now().Add(-time.Hour).Format(time.RFC3339), time.Now().Add(time.Hour).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	o, _ = r.Options()
	if o.Paused || o.ManualStart || !o.InWindow("auto") || !r.windowOpen {
		t.Fatalf("current time window did not open automatically: %+v open=%t", o, r.windowOpen)
	}

	pastStart := time.Now().Add(-2 * time.Hour)
	pastEnd := pastStart.Add(time.Hour)
	if err := r.Schedule(pastStart.Format(time.RFC3339), pastEnd.Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if err := r.PauseFromUI(false); err == nil || !strings.Contains(err.Error(), "赛程已结束") {
		t.Fatalf("P opened an expired schedule: %v", err)
	}
}

func TestAutomaticClosePreservesMainConversationAndDoesNotResumeSchedule(t *testing.T) {
	entered := make(chan struct{}, 4)
	canceled := make(chan struct{}, 4)
	release := make(chan struct{})
	r, _ := scheduleRuntime(t, "auto", func(ctx context.Context, _ agent.Config, _ agent.LocalTurn) (string, error) {
		entered <- struct{}{}
		select {
		case <-ctx.Done():
			canceled <- struct{}{}
			return "", ctx.Err()
		case <-release:
			return "done", nil
		}
	})
	if err := r.Configure("fixture", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if err := r.Schedule(time.Now().Add(-time.Hour).Format(time.RFC3339), time.Now().Add(time.Hour).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.SendFiles("main", "first", nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("Main turn did not start")
	}
	if err := r.PauseFromUI(true); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := r.P.DB.QueryRow("SELECT status FROM turns WHERE session_id=? ORDER BY id DESC LIMIT 1", r.P.Info.MainID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "running" {
		t.Fatalf("closing schedule changed active Main turn to %q", status)
	}
	select {
	case <-canceled:
		t.Fatal("closing schedule cancelled the active Main conversation")
	case <-time.After(80 * time.Millisecond):
	}
	close(release)
	waitScheduleStatus(t, r, r.P.Info.MainID, "completed", 1)

	if _, err := r.SendFiles("main", "second", nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("paused automatic project did not run a direct Main message")
	}
	waitScheduleStatus(t, r, r.P.Info.MainID, "completed", 2)
	o, err := r.Options()
	if err != nil {
		t.Fatal(err)
	}
	if !o.Paused || o.InWindow("auto") {
		t.Fatalf("sending to Main resumed the automatic schedule: %+v", o)
	}
}

func waitScheduleStatus(t *testing.T, r *Runtime, session, want string, count int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var total, done int
		if err := r.P.DB.QueryRow("SELECT count(*),coalesce(sum(status=?),0) FROM turns WHERE session_id=?", want, session).Scan(&total, &done); err == nil &&
			total == count && done == count {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("session %s did not finish %d %s turns", session, count, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func scheduleToolFor(t *testing.T, r *Runtime, text, key string) tool.CoreTool {
	t.Helper()
	o, err := r.Options()
	if err != nil {
		t.Fatal(err)
	}
	for _, candidate := range r.mainTurnTools(o, true, text, key) {
		if candidate.Name() == "contest_schedule" {
			return candidate
		}
	}
	t.Fatal("missing contest_schedule")
	return nil
}

func callScheduleTool(t *testing.T, candidate tool.CoreTool, input string) (bool, string) {
	t.Helper()
	result, err := candidate.Call(t.Context(), json.RawMessage(input), nil)
	if err != nil {
		t.Fatal(err)
	}
	return result.IsError, result.Flatten()
}

func TestMainScheduleToolRequiresNextUserConfirmation(t *testing.T) {
	r, _ := scheduleRuntime(t, "auto", nil)
	if err := r.Configure("fixture", "", "", nil); err != nil {
		t.Fatal(err)
	}
	start := time.Now().Add(2 * time.Hour)
	if err := r.Schedule(start.Format(time.RFC3339), start.Add(time.Hour).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	request := scheduleToolFor(t, r, "请帮我提前开启赛程", "user:one")
	if isErr, out := callScheduleTool(t, request, `{"action":"start","confirmation":"request"}`); isErr || !strings.Contains(out, "confirmation_required") {
		t.Fatalf("request changed or failed: err=%t %s", isErr, out)
	}
	o, _ := r.Options()
	if o.InWindow("auto") {
		t.Fatal("schedule request changed state before confirmation")
	}
	if isErr, out := callScheduleTool(t, request, `{"action":"start","confirmation":"user_confirmed"}`); !isErr || !strings.Contains(out, "同一轮") {
		t.Fatalf("same-turn confirmation was accepted: err=%t %s", isErr, out)
	}
	confirmed := scheduleToolFor(t, r, "确认，开启吧", "user:two")
	if isErr, out := callScheduleTool(t, confirmed, `{"action":"start","confirmation":"user_confirmed"}`); isErr || !strings.Contains(out, `"changed":true`) {
		t.Fatalf("explicit confirmation did not start schedule: err=%t %s", isErr, out)
	}
	o, _ = r.Options()
	if !o.InWindow("auto") || !o.ManualStart {
		t.Fatalf("manual early start not committed: %+v", o)
	}

	stopRequest := scheduleToolFor(t, r, "请关闭赛程", "user:three")
	if isErr, out := callScheduleTool(t, stopRequest, `{"action":"stop","confirmation":"request"}`); isErr || !strings.Contains(out, "confirmation_required") {
		t.Fatalf("stop request failed: err=%t %s", isErr, out)
	}
	negative := scheduleToolFor(t, r, "不要关闭", "user:four")
	if isErr, _ := callScheduleTool(t, negative, `{"action":"stop","confirmation":"user_confirmed"}`); !isErr {
		t.Fatal("negative reply confirmed schedule stop")
	}
	stopConfirmed := scheduleToolFor(t, r, "好的，确认关闭", "user:five")
	if isErr, out := callScheduleTool(t, stopConfirmed, `{"action":"stop","confirmation":"user_confirmed"}`); isErr {
		t.Fatalf("confirmed stop failed: %s", out)
	}
	o, _ = r.Options()
	if o.InWindow("auto") || !o.Paused {
		t.Fatalf("schedule stop not committed: %+v", o)
	}
}

func TestMainScheduleToolOnlyExistsForAutomaticProjects(t *testing.T) {
	p, err := project.Create(t.TempDir(), "manual-tools", "manual")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	r := &Runtime{P: p}
	for _, candidate := range r.mainTurnTools(Options{}, true, "开启赛程", "user:one") {
		if candidate.Name() == "contest_schedule" {
			t.Fatal("manual project exposed automatic schedule controls")
		}
	}
}

func TestScheduleConfirmationRejectsQuestionsAndOppositeActions(t *testing.T) {
	tests := []struct {
		text, action string
		want         bool
	}{
		{"确认，开启吧", "start", true},
		{"可以", "start", true},
		{"ok start", "start", true},
		{"now start", "start", true},
		{"不可以", "start", false},
		{"可以吗？", "start", false},
		{"确认关闭", "start", false},
		{"好的，确认关闭", "stop", true},
		{"stop", "stop", true},
		{"不要关闭", "stop", false},
		{"确认开启", "stop", false},
		{"no", "stop", false},
	}
	for _, tc := range tests {
		if got := explicitScheduleConfirmation(tc.text, tc.action); got != tc.want {
			t.Errorf("explicitScheduleConfirmation(%q, %q)=%t, want %t", tc.text, tc.action, got, tc.want)
		}
	}
}

func TestOptionsMigrationAddsManualStartAndPreservesSettings(t *testing.T) {
	p, err := project.Create(t.TempDir(), "migration", "auto")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if _, err = p.DB.Exec(`CREATE TABLE options(id INTEGER PRIMARY KEY CHECK(id=1),paused INTEGER NOT NULL DEFAULT 0,server TEXT NOT NULL DEFAULT '',start_ms INTEGER NOT NULL DEFAULT 0,end_ms INTEGER NOT NULL DEFAULT 0,writeups INTEGER NOT NULL DEFAULT 1,zone TEXT NOT NULL DEFAULT 'Asia/Shanghai',web_search INTEGER NOT NULL DEFAULT 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err = p.DB.Exec("INSERT INTO options(id) VALUES(1)"); err != nil {
		t.Fatal(err)
	}
	if err := ensureOptionsColumns(p.DB); err != nil {
		t.Fatal(err)
	}
	check := func(want [3]int) {
		t.Helper()
		var got [3]int
		if err := p.DB.QueryRow("SELECT manual_start,gpt_helper,gemini_helper FROM options WHERE id=1").Scan(&got[0], &got[1], &got[2]); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("options after migration = %v, want %v", got, want)
		}
	}
	check([3]int{0, 1, 1})
	if _, err := p.DB.Exec("UPDATE options SET manual_start=1,gpt_helper=0,gemini_helper=0"); err != nil {
		t.Fatal(err)
	}
	if err := ensureOptionsColumns(p.DB); err != nil {
		t.Fatal(err)
	}
	check([3]int{1, 0, 0})
}
