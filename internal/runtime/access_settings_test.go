package runtime

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func callAccessTool(t *testing.T, candidate tool.CoreTool, object map[string]any) (bool, string) {
	t.Helper()
	raw, err := json.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	result, err := candidate.Call(context.Background(), raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	return result.IsError, result.Flatten()
}

func TestAccessSettingsUpdateRequiresExplicitNextTurnConfirmation(t *testing.T) {
	cfg := profileConfig(t, "api", settings.APIConfig{
		Endpoint: "https://old.example", TokenEnv: "OLD_SETTINGS_TOKEN",
	})
	runtime, _ := profileRuntime(t, cfg)
	t.Setenv("OLD_SETTINGS_TOKEN", "old-secret-value")

	change := map[string]any{
		"target":       "api:arbitrary",
		"endpoint":     "https://new.example",
		"endpoint_env": "NEW_SETTINGS_BASE_URL",
		"token_env":    "NEW_SETTINGS_TOKEN",
	}
	request := runtime.accessSettingsUpdateTool(true, "请修改这个接入的地址和变量名", "user:access-request")
	isErr, output := callAccessTool(t, request, change)
	if isErr || !strings.Contains(output, "confirmation_required") || !strings.Contains(output, "https://new.example") {
		t.Fatalf("request = err:%t %s", isErr, output)
	}
	onDisk, err := settings.Load(cfg.Root)
	if err != nil {
		t.Fatal(err)
	}
	if onDisk.APIs["arbitrary"].Endpoint != "https://old.example" || onDisk.APIs["arbitrary"].TokenEnv != "OLD_SETTINGS_TOKEN" {
		t.Fatalf("settings changed before confirmation: %+v", onDisk.APIs["arbitrary"])
	}

	same := map[string]any{}
	for k, v := range change {
		same[k] = v
	}
	same["confirmation"] = "user_confirmed"
	sameTurn := runtime.accessSettingsUpdateTool(true, "请修改这个接入的地址和变量名", "user:access-request")
	if isErr, _ := callAccessTool(t, sameTurn, same); !isErr {
		t.Fatal("same-turn confirmation was accepted")
	}
	internal := runtime.accessSettingsUpdateTool(false, "确认", "auto:events")
	if isErr, _ := callAccessTool(t, internal, same); !isErr {
		t.Fatal("internal turn was accepted as user confirmation")
	}
	negative := runtime.accessSettingsUpdateTool(true, "现在不要修改，先等等", "user:access-negative")
	if isErr, _ := callAccessTool(t, negative, same); !isErr {
		t.Fatal("negative user text was accepted as confirmation")
	}
	question := runtime.accessSettingsUpdateTool(true, "可以修改吗？", "user:access-question")
	if isErr, _ := callAccessTool(t, question, same); !isErr {
		t.Fatal("question was accepted as confirmation")
	}
	mismatch := map[string]any{}
	for k, v := range same {
		mismatch[k] = v
	}
	mismatch["endpoint"] = "https://other.example"
	confirmTool := runtime.accessSettingsUpdateTool(true, "确认修改", "user:access-confirm")
	if isErr, _ := callAccessTool(t, confirmTool, mismatch); !isErr {
		t.Fatal("confirmation with different parameters was accepted")
	}
	isErr, output = callAccessTool(t, confirmTool, same)
	if isErr || !strings.Contains(output, `"changed":true`) {
		t.Fatalf("confirmed update = err:%t %s", isErr, output)
	}
	onDisk, err = settings.Load(cfg.Root)
	if err != nil {
		t.Fatal(err)
	}
	profile := onDisk.APIs["arbitrary"]
	if profile.Endpoint != "https://new.example" || profile.EndpointEnv != "NEW_SETTINGS_BASE_URL" || profile.TokenEnv != "NEW_SETTINGS_TOKEN" {
		t.Fatalf("confirmed settings not persisted: %+v", profile)
	}
	runtime.mu.Lock()
	live := runtime.Config.APIs["arbitrary"]
	runtime.mu.Unlock()
	if live.Endpoint != "https://new.example" {
		t.Fatalf("live engine config was not refreshed: %+v", live)
	}
}

func TestAccessSettingsNeverEchoesTokenAndCanWriteAndClearIt(t *testing.T) {
	cfg := profileConfig(t, "api", settings.APIConfig{Endpoint: "https://old.example"})
	runtime, _ := profileRuntime(t, cfg)
	profile := runtime.Config.APIs["arbitrary"]
	tokenEnv := profile.EffectiveTokenEnv("arbitrary")
	// Make sure the test controls both the environment name and local store.
	t.Setenv(tokenEnv, "")

	request := runtime.accessSettingsUpdateTool(true, "更新 Token", "user:token-request")
	write := map[string]any{"target": "api:arbitrary", "token": "local-token-value", "confirmation": "request"}
	isErr, output := callAccessTool(t, request, write)
	if isErr || strings.Contains(output, "local-token-value") || !strings.Contains(output, "值不显示") {
		t.Fatalf("token request leaked or failed: err:%t %s", isErr, output)
	}
	write["confirmation"] = "user_confirmed"
	confirm := runtime.accessSettingsUpdateTool(true, "同意更新", "user:token-confirm")
	isErr, output = callAccessTool(t, confirm, write)
	if isErr || strings.Contains(output, "local-token-value") {
		t.Fatalf("token confirm leaked or failed: err:%t %s", isErr, output)
	}
	resolved, err := settings.ResolveSecret(cfg.Root, tokenEnv)
	if err != nil || resolved.Value != "local-token-value" || resolved.Source != "config" {
		t.Fatalf("stored token = %+v err=%v", resolved, err)
	}
	get := runtime.accessSettingsGetTool()
	isErr, output = callAccessTool(t, get, map[string]any{})
	if isErr || strings.Contains(output, "local-token-value") || !strings.Contains(output, `"configured":true`) {
		t.Fatalf("settings get leaked token or missed status: err:%t %s", isErr, output)
	}

	clearRequest := runtime.accessSettingsUpdateTool(true, "清除 Token", "user:clear-request")
	clear := map[string]any{"target": "api:arbitrary", "clear_token": "true", "confirmation": "request"}
	if isErr, output = callAccessTool(t, clearRequest, clear); isErr {
		t.Fatalf("clear request failed: %s", output)
	}
	clear["confirmation"] = "user_confirmed"
	clearConfirm := runtime.accessSettingsUpdateTool(true, "确认清除", "user:clear-confirm")
	if isErr, output = callAccessTool(t, clearConfirm, clear); isErr {
		t.Fatalf("clear confirm failed: %s", output)
	}
	if resolution, err := settings.ResolveSecret(cfg.Root, tokenEnv); err != nil || resolution.Value != "" {
		t.Fatalf("token was not cleared: %+v err=%v", resolution, err)
	}
}

func TestExplicitUserConfirmationRejectsQuestionsAndNegations(t *testing.T) {
	for _, text := range []string{"可以修改吗？", "不要修改", "先不改", "不同意", "can you confirm?", "no", "later"} {
		if ExplicitUserConfirmation(text) {
			t.Fatalf("accepted non-confirmation %q", text)
		}
	}
	for _, text := range []string{"确认", "同意修改", "可以", "确认，请执行", "yes, confirm", "approved"} {
		if !ExplicitUserConfirmation(text) {
			t.Fatalf("rejected explicit confirmation %q", text)
		}
	}
}
