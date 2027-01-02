package auto

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/runtime"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func openAutoConfigRuntime(t *testing.T) (*Runtime, *project.Project) {
	t.Helper()
	cfg := eventStreamFixture(t)
	p, err := project.Create(cfg.Root, "automatic-config", "auto")
	if err != nil {
		t.Fatal(err)
	}
	r, err := OpenPaused(t.Context(), p, cfg, func(context.Context, agent.Config, agent.LocalTurn) (string, error) {
		return "ok", nil
	})
	if err != nil {
		_ = p.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		r.Close()
		_ = p.Close()
	})
	return r, p
}

func autoConfigTool(t *testing.T, r *Runtime, name string) tool.CoreTool {
	t.Helper()
	for _, candidate := range r.MainTools(r.Engine, project.Session{Role: "main"}) {
		if candidate.Name() == name {
			return candidate
		}
	}
	t.Fatalf("Auto Main tools are missing %s", name)
	return nil
}

func callAutoConfigTool(t *testing.T, candidate tool.CoreTool, input string) (bool, string) {
	t.Helper()
	result, err := candidate.Call(t.Context(), json.RawMessage(input), nil)
	if err != nil {
		t.Fatal(err)
	}
	return result.IsError, result.Flatten()
}

func autoTurnConfigTool(t *testing.T, r *Runtime, direct bool, userText, turnKey string) tool.CoreTool {
	t.Helper()
	for _, candidate := range r.MainTurnTools(r.Engine, project.Session{Role: "main"}, runtime.Options{}, direct, userText, turnKey) {
		if candidate.Name() == "auto_configure" {
			return candidate
		}
	}
	t.Fatal("Auto Main turn tools are missing auto_configure")
	return nil
}

func callAutoConfigConfirmed(t *testing.T, r *Runtime, input string) (bool, string) {
	t.Helper()
	request := autoTurnConfigTool(t, r, true, "请帮我调整自动项目配置", "user:config-request")
	isErr, output := callAutoConfigTool(t, request, input)
	if isErr {
		return isErr, output
	}
	var object map[string]any
	if err := json.Unmarshal([]byte(input), &object); err != nil {
		t.Fatal(err)
	}
	object["confirmation"] = "user_confirmed"
	raw, _ := json.Marshal(object)
	confirm := autoTurnConfigTool(t, r, true, "确认", "user:config-confirm")
	return callAutoConfigTool(t, confirm, string(raw))
}

func TestAutoMainConfigToolsReplaceScheduleConfirmation(t *testing.T) {
	r, _ := openAutoConfigRuntime(t)
	names := map[string]bool{}
	for _, candidate := range r.MainTools(r.Engine, project.Session{Role: "main"}) {
		names[candidate.Name()] = true
	}
	for _, name := range []string{"auto_config_get", "container_board", "container_allocate", "container_release"} {
		if !names[name] {
			t.Fatalf("Auto Main tools = %v, missing %s", names, name)
		}
	}
	turnNames := map[string]bool{}
	for _, candidate := range r.MainTurnTools(r.Engine, project.Session{Role: "main"}, runtime.Options{}, true, "调整配置", "user:turn") {
		turnNames[candidate.Name()] = true
	}
	if !turnNames["auto_configure"] {
		t.Fatal("Auto Main turn tools are missing confirmation-gated auto_configure")
	}
	if names["contest_schedule"] {
		t.Fatal("Auto Main still exposes the old confirmation-based contest_schedule tool")
	}
	if edits := r.MainEdits(r.Engine, project.Session{Role: "main"}, "", "关闭项目", "user:test"); len(edits) != 0 {
		for _, candidate := range edits {
			if candidate.Name() == "contest_schedule" {
				t.Fatal("Auto Main edits still expose contest_schedule")
			}
		}
	}
	instructions := r.MainInstructions(r.Engine, project.Session{Role: "main"})
	if !strings.Contains(instructions, "auto_config_get") || !strings.Contains(instructions, "auto_configure") {
		t.Fatal("Auto Main instructions do not describe autonomous project configuration")
	}
	if !strings.Contains(instructions, "confirmation") || strings.Contains(instructions, "不需要用户确认") {
		t.Fatal("Auto Main instructions do not require user confirmation for configuration changes")
	}
	if strings.Contains(instructions, "contest_schedule") {
		t.Fatal("Auto Main instructions still point to contest_schedule")
	}
}

func TestAutoMainConfiguresProjectWithoutResettingOtherFields(t *testing.T) {
	r, _ := openAutoConfigRuntime(t)
	get := autoConfigTool(t, r, "auto_config_get")

	isErr, output := callAutoConfigTool(t, get, `{}`)
	if isErr ||
		!strings.Contains(output, `"container_capacity":0`) ||
		!strings.Contains(output, `"container_lease_ms":0`) ||
		!strings.Contains(output, `"auto_max_challenges":5`) ||
		!strings.Contains(output, `"available_platforms":["fixture"]`) {
		t.Fatalf("initial configuration = err:%t %s", isErr, output)
	}

	isErr, output = callAutoConfigConfirmed(t, r, `{
		"server":"fixture",
		"timezone":"Asia/Tokyo",
		"start":"2030-01-02 03:04",
		"end":"2030-01-02 05:06",
		"writeups":"true",
		"web_search":"true",
		"gpt_helper":"false",
		"gemini_helper":"false",
		"auto_max_challenges":999,
		"container_capacity":3,
		"container_lease_seconds":90,
		"run_state":"keep"
	}`)
	if isErr {
		t.Fatalf("full configuration failed: %s", output)
	}
	o, err := r.Options()
	if err != nil {
		t.Fatal(err)
	}
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	wantStart := time.Date(2030, 1, 2, 3, 4, 0, 0, tokyo).UnixMilli()
	wantEnd := time.Date(2030, 1, 2, 5, 6, 0, 0, tokyo).UnixMilli()
	if o.Server != "fixture" || o.Zone != "Asia/Tokyo" || o.Start != wantStart || o.End != wantEnd {
		t.Fatalf("project schedule/platform = %+v", o)
	}
	if !o.Writeups || !o.WebSearch || o.GPTHelper || o.GeminiHelper {
		t.Fatalf("project switches = %+v", o)
	}
	maxEnv, leaseMS, err := r.EnvironmentPolicy()
	if err != nil {
		t.Fatal(err)
	}
	if maxEnv != 3 || leaseMS != 90_000 {
		t.Fatalf("environment policy = capacity %d, lease %d", maxEnv, leaseMS)
	}
	policy, err := readPolicy(r.P.DB)
	if err != nil {
		t.Fatal(err)
	}
	if policy.MaxActiveChallenges != MaxAutoChallenges {
		t.Fatalf("auto admission policy = %+v", policy)
	}

	isErr, output = callAutoConfigConfirmed(t, r, `{"end":"2030-01-02 06:07"}`)
	if isErr {
		t.Fatalf("partial configuration failed: %s", output)
	}
	o, err = r.Options()
	if err != nil {
		t.Fatal(err)
	}
	wantEnd = time.Date(2030, 1, 2, 6, 7, 0, 0, tokyo).UnixMilli()
	if o.Start != wantStart || o.End != wantEnd || o.Server != "fixture" || o.Zone != "Asia/Tokyo" ||
		!o.Writeups || !o.WebSearch || o.GPTHelper || o.GeminiHelper {
		t.Fatalf("partial configuration reset another field: %+v", o)
	}
	maxEnv, leaseMS, err = r.EnvironmentPolicy()
	if err != nil {
		t.Fatal(err)
	}
	if maxEnv != 3 || leaseMS != 90_000 {
		t.Fatalf("partial configuration reset environment policy: %d/%d", maxEnv, leaseMS)
	}

	isErr, output = callAutoConfigConfirmed(t, r, `{"run_state":"start"}`)
	if isErr {
		t.Fatalf("manual start failed: %s", output)
	}
	o, _ = r.Options()
	if !o.InWindow("auto") || !o.ManualStart {
		t.Fatalf("manual start was not applied: %+v", o)
	}
	isErr, output = callAutoConfigConfirmed(t, r, `{"run_state":"stop"}`)
	if isErr {
		t.Fatalf("manual stop failed: %s", output)
	}
	o, _ = r.Options()
	if o.InWindow("auto") || !o.Paused {
		t.Fatalf("manual stop was not applied: %+v", o)
	}

	isErr, output = callAutoConfigConfirmed(t, r, `{"clear_schedule":"true"}`)
	if isErr {
		t.Fatalf("clear schedule failed: %s", output)
	}
	o, _ = r.Options()
	if o.Start != 0 || o.End != 0 || !o.Unscheduled() {
		t.Fatalf("schedule was not cleared: %+v", o)
	}
}

func TestAutoConfigureRequiresNextTurnUserConfirmation(t *testing.T) {
	r, _ := openAutoConfigRuntime(t)
	before, err := r.Options()
	if err != nil {
		t.Fatal(err)
	}
	request := autoTurnConfigTool(t, r, true, "把 Writeup 打开", "user:auto-config-request")
	isErr, output := callAutoConfigTool(t, request, `{"writeups":"true"}`)
	if isErr || !strings.Contains(output, "confirmation_required") {
		t.Fatalf("request = err:%t %s", isErr, output)
	}
	after, _ := r.Options()
	if after != before {
		t.Fatalf("configuration changed before confirmation: %+v -> %+v", before, after)
	}

	sameTurn := autoTurnConfigTool(t, r, true, "把 Writeup 打开", "user:auto-config-request")
	if isErr, _ := callAutoConfigTool(t, sameTurn, `{"writeups":"true","confirmation":"user_confirmed"}`); !isErr {
		t.Fatal("same-turn confirmation was accepted")
	}
	internal := autoTurnConfigTool(t, r, false, "确认", "auto:events")
	if isErr, _ := callAutoConfigTool(t, internal, `{"writeups":"true","confirmation":"user_confirmed"}`); !isErr {
		t.Fatal("internal turn was accepted as user confirmation")
	}
	mismatch := autoTurnConfigTool(t, r, true, "确认", "user:auto-config-confirm")
	if isErr, _ := callAutoConfigTool(t, mismatch, `{"writeups":"false","confirmation":"user_confirmed"}`); !isErr {
		t.Fatal("confirmation with different parameters was accepted")
	}
	if after, _ = r.Options(); after != before {
		t.Fatalf("rejected confirmation changed configuration: %+v", after)
	}
	confirm := autoTurnConfigTool(t, r, true, "确认，打开 Writeup", "user:auto-config-confirm")
	isErr, output = callAutoConfigTool(t, confirm, `{"writeups":"true","confirmation":"user_confirmed"}`)
	if isErr || !strings.Contains(output, `"changed":true`) {
		t.Fatalf("confirmed configuration failed: err:%t %s", isErr, output)
	}
	after, _ = r.Options()
	if !after.Writeups {
		t.Fatalf("confirmed configuration was not applied: %+v", after)
	}
}

func TestAutoMainRejectsInvalidConfigurationWithoutChangingStoredValues(t *testing.T) {
	r, _ := openAutoConfigRuntime(t)
	before, err := r.Options()
	if err != nil {
		t.Fatal(err)
	}
	maxBefore, leaseBefore, err := r.EnvironmentPolicy()
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{
		`{"timezone":"Not/AZone"}`,
		`{"start":"not-a-date"}`,
		`{"start":"2030-01-02 10:00","end":"2030-01-02 09:00"}`,
		`{"server":"missing"}`,
		`{"container_capacity":-1}`,
		`{"container_lease_seconds":-1}`,
		`{"auto_max_challenges":0}`,
		`{"auto_max_challenges":1000}`,
	} {
		if isErr, _ := callAutoConfigConfirmed(t, r, input); !isErr {
			t.Fatalf("invalid configuration was accepted: %s", input)
		}
		after, err := r.Options()
		if err != nil {
			t.Fatal(err)
		}
		if after != before {
			t.Fatalf("invalid configuration %s changed options: %+v -> %+v", input, before, after)
		}
		maxAfter, leaseAfter, err := r.EnvironmentPolicy()
		if err != nil {
			t.Fatal(err)
		}
		if maxAfter != maxBefore || leaseAfter != leaseBefore {
			t.Fatalf("invalid configuration %s changed environment policy", input)
		}
	}
}

func TestAutoPolicyAcceptsMaximum999AndRejectsOutOfRangeValues(t *testing.T) {
	r, _ := openAutoConfigRuntime(t)
	if _, err := r.SetAutoMaxActive(MaxAutoChallenges); err != nil {
		t.Fatalf("maximum auto admission limit was rejected: %v", err)
	}
	for _, value := range []int{0, MaxAutoChallenges + 1} {
		if _, err := r.SetAutoMaxActive(value); err == nil {
			t.Fatalf("out-of-range auto admission limit was accepted: %d", value)
		}
	}
	policy, err := readPolicy(r.P.DB)
	if err != nil {
		t.Fatal(err)
	}
	if policy.MaxActiveChallenges != MaxAutoChallenges {
		t.Fatalf("rejected policy changed stored limit to %d", policy.MaxActiveChallenges)
	}
}

func TestEnvironmentPolicyMigratesOnlyImplicitOldDefaults(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, err := project.Create(cfg.Root, "environment-policy", "auto")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	run := func(context.Context, agent.Config, agent.LocalTurn) (string, error) { return "ok", nil }

	open := func() *runtime.Engine {
		core, err := runtime.OpenPaused(t.Context(), p, cfg, run)
		if err != nil {
			t.Fatal(err)
		}
		return core
	}
	core := open()
	maxEnv, leaseMS, err := core.EnvironmentPolicy()
	if err != nil {
		t.Fatal(err)
	}
	if maxEnv != 0 || leaseMS != 0 {
		core.Close()
		t.Fatalf("new project has implicit environment policy %d/%d", maxEnv, leaseMS)
	}
	if err := core.ConfigureEnvironmentPolicy(1, 1_200_000); err != nil {
		core.Close()
		t.Fatal(err)
	}
	core.Close()

	core = open()
	maxEnv, leaseMS, err = core.EnvironmentPolicy()
	if err != nil {
		core.Close()
		t.Fatal(err)
	}
	if maxEnv != 1 || leaseMS != 1_200_000 {
		core.Close()
		t.Fatalf("explicit capacity-one policy was migrated away: %d/%d", maxEnv, leaseMS)
	}
	core.Close()

	if _, err := p.DB.Exec(`UPDATE environment_policy
 SET max_environments=1,lease_ms=1200000,updated_ms=0 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	core = open()
	defer core.Close()
	maxEnv, leaseMS, err = core.EnvironmentPolicy()
	if err != nil {
		t.Fatal(err)
	}
	if maxEnv != 0 || leaseMS != 0 {
		t.Fatalf("old implicit capacity-one policy was not migrated: %d/%d", maxEnv, leaseMS)
	}
}
