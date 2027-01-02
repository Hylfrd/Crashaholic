package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func legacyConnectionTokenProfile() contest.Profile {
	schema := func(required ...any) map[string]any {
		properties := map[string]any{}
		for _, raw := range required {
			name := raw.(string)
			properties[name] = map[string]any{"type": "string"}
		}
		return map[string]any{"type": "object", "properties": properties, "required": required}
	}
	authHeader := map[string]any{"BENCHMARK_TOKEN": map[string]any{"$connection": "token"}}
	argHeader := map[string]any{"BENCHMARK_TOKEN": map[string]any{"$arg": "token"}}
	return contest.Profile{
		Version: 1, Transport: contest.TransportHTTP,
		Tools: []contest.ProfileTool{
			{
				Tool: contest.Tool{
					Name: "list_challenges", Description: "Read-only challenge list.",
					InputSchema: schema("token"),
					Annotations: map[string]any{"readOnlyHint": true},
				},
				Call: contest.ProfileCall{HTTP: &contest.HTTPCall{Method: "GET", Path: "/openapi/v1/challenges", Headers: argHeader}},
			},
			{
				Tool: contest.Tool{
					Name: "submit_flag", Description: "Submit an answer.",
					InputSchema: schema("unique_code", "flag"),
					Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": true},
				},
				Call: contest.ProfileCall{HTTP: &contest.HTTPCall{
					Method: "POST", Path: "/openapi/v1/submit",
					Headers: authHeader,
					Body:    map[string]any{"unique_code": map[string]any{"$arg": "unique_code"}, "flag": map[string]any{"$arg": "flag"}},
				}},
			},
		},
		Bindings: contest.ProfileBindings{
			Snapshot: &contest.SnapshotBinding{Method: "list_challenges", IDPath: "/unique_code", NamePath: "/unique_code"},
			Submission: &contest.SubmissionBinding{
				Method: "submit_flag", FlagPath: "/flag",
				VerdictPath: "/correct", AcceptedValues: []string{"true"}, RejectedValues: []string{"false"},
				DuplicateValues: []string{"duplicate"},
			},
		},
	}
}

func TestLegacyHTTPTokenTemplatesCanonicalizeToTopLevelAuth(t *testing.T) {
	raw, _ := json.Marshal(legacyConnectionTokenProfile())
	profile, _, err := parsePlatformProfile("api:arbitrary", raw)
	if err != nil {
		t.Fatal(err)
	}
	if profile.Auth == nil || profile.Auth.In != "header" || profile.Auth.Name != "BENCHMARK_TOKEN" {
		t.Fatalf("auth = %+v", profile.Auth)
	}
	for _, tool := range profile.Tools {
		if tool.Call.HTTP.Headers != nil && tool.Call.HTTP.Headers["BENCHMARK_TOKEN"] != nil {
			t.Fatalf("tool %q still has legacy token header: %v", tool.Name, tool.Call.HTTP.Headers)
		}
	}
	list, _ := profile.Tool("list_challenges")
	props, _ := list.InputSchema["properties"].(map[string]any)
	if props["token"] != nil {
		t.Fatalf("token input leaked into model schema: %v", list.InputSchema)
	}
	if required, ok := list.InputSchema["required"].([]any); ok && len(required) != 0 {
		t.Fatalf("required token was not removed: %v", required)
	}
	if profile.Bindings.Submission.ChallengePath != "/unique_code" {
		t.Fatalf("challenge_path was not inferred from snapshot id: %+v", profile.Bindings.Submission)
	}
}

func TestHTTPAuthCanonicalizationRejectsConflictsAndBodyTokens(t *testing.T) {
	profile := legacyConnectionTokenProfile()
	profile.Tools[1].Call.HTTP.Headers = map[string]any{"Authorization": map[string]any{"$connection": "token"}}
	raw, _ := json.Marshal(profile)
	if _, _, err := parsePlatformProfile("api:arbitrary", raw); err == nil || !strings.Contains(err.Error(), "多个认证位置") {
		t.Fatalf("conflicting auth positions err=%v", err)
	}
	profile = legacyConnectionTokenProfile()
	profile.Tools[1].Call.HTTP.Headers = nil
	profile.Tools[1].Call.HTTP.Body.(map[string]any)["token"] = map[string]any{"$connection": "token"}
	raw, _ = json.Marshal(profile)
	if _, _, err := parsePlatformProfile("api:arbitrary", raw); err == nil || !strings.Contains(err.Error(), "top-level auth") {
		t.Fatalf("body token err=%v", err)
	}
}

func TestBindingValidationRequiresCoverageOfRequiredInputs(t *testing.T) {
	profile := arbitraryHTTPProfile()
	profile.Tools = append(profile.Tools, contest.ProfileTool{
		Tool: contest.Tool{
			Name: "filteredTasks", Description: "Read-only filtered task list.",
			InputSchema: map[string]any{
				"type": "object", "required": []any{"filter"},
				"properties": map[string]any{"filter": map[string]any{"type": "string"}},
			},
			Annotations: map[string]any{"readOnlyHint": true},
		},
		Call: contest.ProfileCall{HTTP: &contest.HTTPCall{Method: "GET", Path: "/v9/tasks/filtered"}},
	})
	profile.Bindings.Snapshot = &contest.SnapshotBinding{Method: "filteredTasks", IDPath: "/taskId"}
	raw, _ := json.Marshal(profile)
	if _, _, err := parsePlatformProfile("api:arbitrary", raw); err == nil || !strings.Contains(err.Error(), "必填输入") {
		t.Fatalf("snapshot required input err=%v", err)
	}

	profile = arbitraryHTTPProfile()
	for i := range profile.Tools {
		if profile.Tools[i].Name == "tryAnswer" {
			profile.Tools[i].InputSchema["required"] = []any{"task_id", "answer"}
		}
	}
	profile.Bindings.Submission.ChallengePath = ""
	raw, _ = json.Marshal(profile)
	if _, _, err := parsePlatformProfile("api:arbitrary", raw); err == nil || !strings.Contains(err.Error(), "challenge_path") {
		t.Fatalf("submission required input err=%v", err)
	}
	profile = arbitraryHTTPProfile()
	profile.Bindings.Submission.ChallengePath = "/task_id"
	raw, _ = json.Marshal(profile)
	if _, _, err := parsePlatformProfile("api:arbitrary", raw); err != nil {
		t.Fatalf("valid binding rejected: %v", err)
	}
}

func TestPlatformProfileSetPreflightPreservesPreviousProfileOnFailure(t *testing.T) {
	var fail atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Access-Key") != "access-value" {
			http.Error(w, `{"code":"denied","message":"bad header"}`, http.StatusUnauthorized)
			return
		}
		if fail.Load() {
			http.Error(w, `{"code":"unavailable","message":"temporary failure"}`, http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"payload": map[string]any{"rows": []any{map[string]any{"taskId": "Alpha-7", "title": "Alpha"}}},
		})
	}))
	defer server.Close()
	cfg := profileConfig(t, "api", settings.APIConfig{Endpoint: server.URL})
	t.Setenv("ARBITRARY_ACCESS", "access-value")
	runtime, _ := profileRuntime(t, cfg)
	installProfile(t, runtime, "api:arbitrary", arbitraryHTTPProfile())

	main, err := runtime.P.Session(runtime.P.Info.MainID)
	if err != nil {
		t.Fatal(err)
	}
	setTool := func() tool.CoreTool {
		for _, candidate := range runtime.platformProfileTools("api:arbitrary", main) {
			if candidate.Name() == "platform_profile_set" {
				return candidate
			}
		}
		t.Fatal("platform_profile_set missing")
		return nil
	}()
	candidate := arbitraryHTTPProfile()
	candidate.Title = "Broken candidate"
	raw, _ := json.Marshal(map[string]any{"profile": candidate})
	fail.Store(true)
	result, err := setTool.Call(context.Background(), raw, nil)
	if err != nil || !result.IsError || !strings.Contains(result.Flatten(), "未激活") {
		t.Fatalf("failed preflight = %s err=%v", result.Flatten(), err)
	}
	still, ok, err := runtime.platformProfile("api:arbitrary")
	if err != nil || !ok || still.Title == "Broken candidate" {
		t.Fatalf("previous profile was overwritten: %+v ok=%v err=%v", still, ok, err)
	}
	fail.Store(false)
	candidate.Title = "Validated candidate"
	raw, _ = json.Marshal(map[string]any{"profile": candidate})
	result, err = setTool.Call(context.Background(), raw, nil)
	if err != nil || result.IsError || !strings.Contains(result.Flatten(), `"checked":true`) {
		t.Fatalf("valid preflight = %s err=%v", result.Flatten(), err)
	}
	updated, ok, err := runtime.platformProfile("api:arbitrary")
	if err != nil || !ok || updated.Title != "Validated candidate" {
		t.Fatalf("validated profile was not saved: %+v ok=%v err=%v", updated, ok, err)
	}
}

func TestDuplicateVerdictMatchesStructuredErrorCode(t *testing.T) {
	binding := submissionBinding{
		VerdictPath: "/correct", AcceptedValues: []string{"true"}, RejectedValues: []string{"false"},
		DuplicateValues: []string{"duplicate"},
	}
	status, evidence := binding.interpret(map[string]any{"code": "duplicate", "message": "already submitted"}, true)
	if status != "DUPLICATE" || !strings.Contains(evidence, "duplicate") {
		t.Fatalf("status=%s evidence=%q", status, evidence)
	}
	if status, _ := binding.interpret(map[string]any{"correct": false}, false); status != "REJECTED" {
		t.Fatalf("boolean verdict status=%s", status)
	}
}

func TestPlatformConfigurationErrorWakesMainOnceWithRedaction(t *testing.T) {
	cfg := profileConfig(t, "api", settings.APIConfig{Endpoint: "https://arbitrary.invalid"})
	runtime, projectDB := profileRuntime(t, cfg)
	profile := runtime.Config.APIs["arbitrary"]
	t.Setenv(profile.EffectiveTokenEnv("arbitrary"), "very-secret-token-value")

	cause := errors.New("missing platform credential: very-secret-token-value")
	if err := runtime.recordPlatformSyncError("api:arbitrary", cause); err != nil {
		t.Fatal(err)
	}
	var message string
	if err := projectDB.DB.QueryRow("SELECT last_error FROM platform_sync WHERE server='api:arbitrary'").Scan(&message); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(message, "very-secret-token-value") || !strings.Contains(message, "[REDACTED]") {
		t.Fatalf("sync error was not redacted: %q", message)
	}
	countRepairs := func() int {
		var n int
		if err := projectDB.DB.QueryRow("SELECT count(*) FROM turns WHERE request_key LIKE 'platform-repair:%'").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := countRepairs(); got != 1 {
		t.Fatalf("configuration error enqueued %d repair turns, want 1", got)
	}
	if err := runtime.recordPlatformSyncError("api:arbitrary", cause); err != nil {
		t.Fatal(err)
	}
	if got := countRepairs(); got != 1 {
		t.Fatalf("duplicate configuration error enqueued another turn: %d", got)
	}
	if err := runtime.recordPlatformSyncError("api:arbitrary", errors.New("platform transport unavailable; outcome unknown")); err != nil {
		t.Fatal(err)
	}
	if got := countRepairs(); got != 1 {
		t.Fatalf("transient transport error enqueued a repair turn: %d", got)
	}
	var repair string
	if err := projectDB.DB.QueryRow("SELECT message FROM turns WHERE request_key LIKE 'platform-repair:%' LIMIT 1").Scan(&repair); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(repair, "very-secret-token-value") || !strings.Contains(repair, "platform_profile_get") {
		t.Fatalf("repair turn message = %q", repair)
	}
}
