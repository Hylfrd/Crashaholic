package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func profileConfig(t *testing.T, update string, value any) settings.Config {
	t.Helper()
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = settings.Update(cfg, update, func(next *settings.Config) error {
		switch update {
		case "api":
			next.APIs["arbitrary"] = value.(settings.APIConfig)
		case "sdk":
			next.SDKs["arbitrary"] = value.(settings.SDKConfig)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func profileRuntime(t *testing.T, cfg settings.Config) (*Engine, *project.Project) {
	t.Helper()
	projectDB, err := project.Create(cfg.Root, "profile-test", "auto")
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := Open(t.Context(), projectDB, cfg, func(context.Context, agent.Config, agent.LocalTurn) (string, error) {
		return "", nil
	})
	if err != nil {
		_ = projectDB.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		runtime.Close()
		_ = projectDB.Close()
	})
	return runtime, projectDB
}

func installProfile(t *testing.T, runtime *Engine, server string, profile contest.Profile) {
	t.Helper()
	raw, err := json.Marshal(profile)
	if err != nil {
		t.Fatal(err)
	}
	parsed, digest, err := parsePlatformProfile(server, raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.savePlatformProfile(server, parsed, digest); err != nil {
		t.Fatal(err)
	}
}

func arbitraryHTTPProfile() contest.Profile {
	schema := map[string]any{
		"type": "object", "additionalProperties": false,
		"properties": map[string]any{
			"task_id": map[string]any{"type": "string"},
			"answer":  map[string]any{"type": "string"},
		},
	}
	return contest.Profile{
		Version: 1, Title: "Arbitrary service", Transport: contest.TransportHTTP,
		Auth:        &contest.ProfileAuth{In: "header", Name: "X-Access-Key", Secret: "access"},
		Credentials: []contest.ProfileSecret{{Name: "access", Env: "ARBITRARY_ACCESS"}},
		Tools: []contest.ProfileTool{
			{
				Tool: contest.Tool{
					Name: "fetchTasks", Description: "Returns the task catalogue without changing it.",
					InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
					Annotations: map[string]any{"readOnlyHint": true, "destructiveHint": false},
				},
				Call: contest.ProfileCall{HTTP: &contest.HTTPCall{Method: "GET", Path: "/v9/tasks/list"}},
			},
			{
				Tool: contest.Tool{
					Name: "tryAnswer", Description: "Submit one answer.",
					InputSchema: schema,
					Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": true},
				},
				Call: contest.ProfileCall{HTTP: &contest.HTTPCall{
					Method: "POST", Path: "/v9/answer",
					Body: map[string]any{
						"task":   map[string]any{"$arg": "task_id"},
						"answer": map[string]any{"$arg": "answer"},
					},
				}},
			},
		},
		Bindings: contest.ProfileBindings{
			Snapshot: &contest.SnapshotBinding{
				Method: "fetchTasks", ItemsPath: "/payload/rows", IDPath: "/taskId", NamePath: "/title",
				DifficultyPath: "/level",
			},
			Submission: &contest.SubmissionBinding{
				Method: "tryAnswer", FlagPath: "/answer", ChallengePath: "/task_id",
				VerdictPath: "/result/state", AcceptedValues: []string{"ok"},
				RejectedValues: []string{"wrong"}, DuplicateValues: []string{"already"},
			},
			Progress: &contest.ProgressBinding{
				FlagCount: "/progress/total", CorrectFlagCount: "/progress/solved",
				Completed: "/progress/done", Score: "/progress/score",
			},
		},
	}
}

func TestHTTPProfileUsesArbitraryOperationsAndSnapshotContract(t *testing.T) {
	var mu sync.Mutex
	rows := []map[string]any{
		{"taskId": "Alpha-7", "title": "Alpha", "level": "easy", "progress": map[string]any{"total": 2, "solved": 1}},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Access-Key") != "access-value" {
			http.Error(w, `{"code":"denied","message":"bad header"}`, http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v9/tasks/list":
			mu.Lock()
			payload := append([]map[string]any{}, rows...)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"payload": map[string]any{"rows": payload}})
		case "/v9/answer":
			var request map[string]any
			_ = json.NewDecoder(r.Body).Decode(&request)
			if request["answer"] == "denied" {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": "forbidden", "message": "secret access-value refused",
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result":   map[string]any{"state": "already"},
				"progress": map[string]any{"total": 2, "solved": 1, "done": false, "score": 50},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	cfg := profileConfig(t, "api", settings.APIConfig{Endpoint: server.URL})
	t.Setenv("ARBITRARY_ACCESS", "access-value")
	runtime, _ := profileRuntime(t, cfg)
	installProfile(t, runtime, "api:arbitrary", arbitraryHTTPProfile())

	session, err := runtime.openPlatform(context.Background(), "api:arbitrary")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	discovery, err := session.Discover(context.Background())
	if err != nil || len(discovery.Tools) != 2 {
		t.Fatalf("discovery=%+v err=%v", discovery, err)
	}
	source, ok, err := runtime.platformSource("api:arbitrary")
	if err != nil || !ok || source.Method != "fetchTasks" {
		t.Fatalf("source=%+v ok=%v err=%v", source, ok, err)
	}
	first, err := runtime.pollPlatformSnapshot(context.Background(), "api:arbitrary", session, source, "", 0)
	if err != nil || len(first.Events) != 1 || first.Events[0].Subject.ID != "Alpha-7" {
		t.Fatalf("first snapshot=%+v err=%v", first, err)
	}
	if err := runtime.ingestPlatformBatch("api:arbitrary", first); err != nil {
		t.Fatal(err)
	}
	same, err := runtime.pollPlatformSnapshot(context.Background(), "api:arbitrary", session, source, first.Cursor, 0)
	if err != nil || len(same.Events) != 0 {
		t.Fatalf("unchanged snapshot=%+v err=%v", same, err)
	}
	mu.Lock()
	rows[0]["title"] = "Alpha renamed"
	mu.Unlock()
	changed, err := runtime.pollPlatformSnapshot(context.Background(), "api:arbitrary", session, source, same.Cursor, 0)
	if err != nil || len(changed.Events) != 1 || changed.Events[0].Subject.Name != "Alpha renamed" {
		t.Fatalf("changed snapshot=%+v err=%v", changed, err)
	}
	if err := runtime.ingestPlatformBatch("api:arbitrary", changed); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	rows = nil
	mu.Unlock()
	hidden, err := runtime.pollPlatformSnapshot(context.Background(), "api:arbitrary", session, source, changed.Cursor, 0)
	if err != nil || len(hidden.Events) != 1 || hidden.Events[0].Type != "challenge.hidden" || hidden.Events[0].Route != "status" {
		t.Fatalf("hidden snapshot=%+v err=%v", hidden, err)
	}
	value, err := session.Call(context.Background(), "tryAnswer", map[string]any{"task_id": "Alpha-7", "answer": "flag{x}"})
	if err != nil {
		t.Fatal(err)
	}
	data := observationData(marshal(value))
	binding, bound, err := runtime.submissionBinding("api:arbitrary")
	if err != nil || !bound {
		t.Fatalf("binding=%+v bound=%v err=%v", binding, bound, err)
	}
	status, evidence := binding.interpret(data, false)
	if status != "DUPLICATE" || !strings.Contains(evidence, "already") {
		t.Fatalf("status=%s evidence=%q", status, evidence)
	}
	status, _ = submissionBinding{VerdictPath: "/state", AcceptedValues: []string{"ok"}}.interpret(
		map[string]any{"state": "forbidden", "message": "permission denied"}, true,
	)
	if status != "ERROR" {
		t.Fatalf("structured platform error became %s", status)
	}
	canonical := runtime.canonicalProgressData("api:arbitrary", data.(map[string]any))
	if canonical["correct_flag_count"] == nil || canonical["is_completed"] == nil {
		t.Fatalf("canonical progress=%v", canonical)
	}
	_, callErr := session.Call(context.Background(), "tryAnswer", map[string]any{"task_id": "Alpha-7", "answer": "denied"})
	var platformErr *contest.ProfileCallError
	if !errors.As(callErr, &platformErr) || platformErr.Status != http.StatusForbidden ||
		platformErr.Code != "forbidden" || strings.Contains(platformErr.Message, "access-value") {
		t.Fatalf("structured HTTP error=%#v", callErr)
	}
}

func TestPythonProfileUsesDeclaredFactoryAndNeverHardcodesSDK(t *testing.T) {
	root := t.TempDir()
	const module = `
class Client:
    def __init__(self, base_url, credential):
        self.base_url = base_url
        self.credential = credential
    def __enter__(self):
        return self
    def __exit__(self, *args):
        return False
    def quiet_call(self, task_id):
        return {"task_id": task_id, "credential_seen": bool(self.credential),
                "credential_echo": self.credential, "base": self.base_url}
`
	if err := os.WriteFile(filepath.Join(root, "acme_custom_sdk.py"), []byte(module), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PYTHONPATH", root+string(os.PathListSeparator)+os.Getenv("PYTHONPATH"))
	t.Setenv("ACME_SECRET", "secret-value")
	cfg := profileConfig(t, "sdk", settings.SDKConfig{Python: "python", Endpoint: "https://custom.invalid"})
	runtime, _ := profileRuntime(t, cfg)
	profile := contest.Profile{
		Version: 1, Transport: contest.TransportPython,
		Factory:     "acme_custom_sdk:Client",
		Credentials: []contest.ProfileSecret{{Name: "api", Env: "ACME_SECRET"}},
		Constructor: map[string]any{
			"base_url":   map[string]any{"$connection": "endpoint"},
			"credential": map[string]any{"$secret": "api"},
		},
		Tools: []contest.ProfileTool{{
			Tool: contest.Tool{
				Name: "quiet_call", Description: "Return the selected task without changing it.",
				InputSchema: map[string]any{
					"type":       "object",
					"properties": map[string]any{"task_id": map[string]any{"type": "string"}},
					"required":   []any{"task_id"},
				},
				Annotations: map[string]any{"readOnlyHint": true, "destructiveHint": false},
			},
			Call: contest.ProfileCall{Python: &contest.PythonCall{
				Method:  "quiet_call",
				Keyword: map[string]any{"task_id": map[string]any{"$arg": "task_id"}},
			}},
		}},
	}
	installProfile(t, runtime, "sdk:arbitrary", profile)
	session, err := runtime.openPlatform(context.Background(), "sdk:arbitrary")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	value, err := session.Call(context.Background(), "quiet_call", map[string]any{"task_id": "T-9"})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := value.(map[string]any)
	if data["task_id"] != "T-9" || data["credential_seen"] != true || data["base"] != "https://custom.invalid" ||
		data["credential_echo"] != "[REDACTED]" {
		t.Fatalf("python result=%v", value)
	}
}

func TestPlatformProfileSetValidatesAndSeedsSemanticBindings(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Access-Key") != "access-value" {
			http.Error(w, `{"code":"denied","message":"bad header"}`, http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/v9/tasks/list" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"payload": map[string]any{"rows": []any{
				map[string]any{"taskId": "Alpha-7", "title": "Alpha", "level": "easy"},
			}},
		})
	}))
	defer server.Close()
	cfg := profileConfig(t, "api", settings.APIConfig{Endpoint: server.URL})
	t.Setenv("ARBITRARY_ACCESS", "access-value")
	runtime, _ := profileRuntime(t, cfg)
	main, err := runtime.P.Session(runtime.P.Info.MainID)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(arbitraryHTTPProfile())
	tools := runtime.platformProfileTools("api:arbitrary", main)
	var setToolName string
	for _, candidate := range tools {
		if candidate.Name() == "platform_profile_set" {
			setToolName = candidate.Name()
			args, _ := json.Marshal(map[string]any{"profile": json.RawMessage(raw)})
			result, callErr := candidate.Call(context.Background(), args, nil)
			if callErr != nil || result.IsError || !strings.Contains(result.Flatten(), `"configured":true`) {
				t.Fatalf("set %s result=%s err=%v", setToolName, result.Flatten(), callErr)
			}
		}
	}
	if setToolName == "" {
		t.Fatal("platform_profile_set is missing")
	}
	if _, ok, err := runtime.platformProfile("api:arbitrary"); err != nil || !ok {
		t.Fatalf("profile ok=%v err=%v", ok, err)
	}
	submission, ok, err := runtime.submissionBinding("api:arbitrary")
	if err != nil || !ok || submission.Method != "tryAnswer" || len(submission.DuplicateValues) != 1 {
		t.Fatalf("submission=%+v ok=%v err=%v", submission, ok, err)
	}
	if source, ok, err := runtime.platformSource("api:arbitrary"); err != nil || !ok || source.Method != "fetchTasks" {
		t.Fatalf("source=%+v ok=%v err=%v", source, ok, err)
	}
	secondDB, err := project.Create(cfg.Root, "second-auto", "auto")
	if err != nil {
		t.Fatal(err)
	}
	second, err := Open(t.Context(), secondDB, cfg, func(context.Context, agent.Config, agent.LocalTurn) (string, error) {
		return "", nil
	})
	if err != nil {
		_ = secondDB.Close()
		t.Fatal(err)
	}
	defer func() { second.Close(); _ = secondDB.Close() }()
	if _, ok, err := second.platformProfile("api:arbitrary"); err != nil || !ok {
		t.Fatalf("shared profile ok=%v err=%v", ok, err)
	}
	if secondSource, ok, err := second.platformSource("api:arbitrary"); err != nil || !ok || secondSource.Method != "fetchTasks" {
		t.Fatalf("reused source=%+v ok=%v err=%v", secondSource, ok, err)
	}
	updated := arbitraryHTTPProfile()
	updated.Title = "Updated shared profile"
	raw, _ = json.Marshal(updated)
	parsed, digest, err := parsePlatformProfile("api:arbitrary", raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.savePlatformProfile("api:arbitrary", parsed, digest); err != nil {
		t.Fatal(err)
	}
	reloaded, ok, err := second.platformProfile("api:arbitrary")
	if err != nil || !ok || reloaded.Title != updated.Title {
		t.Fatalf("updated shared profile=%+v ok=%v err=%v", reloaded, ok, err)
	}
}

func TestCheckPlatformRequiresProfileInsteadOfGuessingVendor(t *testing.T) {
	cfg := profileConfig(t, "api", settings.APIConfig{Endpoint: "https://arbitrary.invalid"})
	_, err := CheckPlatform(context.Background(), cfg, "api:arbitrary")
	if err == nil || !strings.Contains(err.Error(), "platform profile") {
		t.Fatalf("err=%v", err)
	}
}

func TestSubmissionBindingSupportsNestedArrays(t *testing.T) {
	root := map[string]any{}
	if err := setSubmissionPointer(root, "/answers/0/value", "flag{x}"); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(root)
	if string(raw) != `{"answers":[{"value":"flag{x}"}]}` {
		t.Fatalf("payload=%s", raw)
	}
	schema := contest.Tool{InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{"answers": map[string]any{
			"type": "array",
			"items": map[string]any{"type": "object", "properties": map[string]any{
				"value": map[string]any{"type": "string"},
			}},
		}},
	}}
	if err := validateInputPointer(schema, "/answers/0/value", "flag_path"); err != nil {
		t.Fatal(err)
	}
}

func ExampleProfile() {
	fmt.Println(contest.ProfileVersion, contest.TransportHTTP, contest.TransportPython)
	// Output: 1 http python
}
