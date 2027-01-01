package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func TestHTTPAPIPlatformAdapterNormalizesOperationsAndEvents(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("BENCHMARK_TOKEN") != "api-token" {
			http.Error(w, `{"code":"task_not_found","message":"bad token"}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/openapi/v1/challenges":
			fmt.Fprint(w, `[{"unique_code":"web-1","description":"problem","difficulty":"easy","level":1,"total_score":100,"flag_count":2,"correct_flag_count":1,"is_completed":false,"container_status":"stopped","container_addr":[]}]`)
		case "/openapi/v1/challenges/start":
			fmt.Fprint(w, `{"unique_code":"web-1","container_addr":["10.0.0.1:8080"]}`)
		case "/openapi/v1/challenges/hint":
			fmt.Fprint(w, `{"unique_code":"web-1","hint":"try base32"}`)
		case "/openapi/v1/challenges/submit":
			fmt.Fprint(w, `{"correct":true,"awarded":50,"cumulative_score":50,"correct_flag_count":2,"total_flag_count":2,"matched_flag_index":1}`)
		case "/openapi/v1/challenges/close":
			fmt.Fprint(w, `{"unique_code":"web-1","closed":true}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = settings.Update(cfg, "api", func(next *settings.Config) error {
		next.APIs["bench"] = settings.APIConfig{Endpoint: server.URL}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = cfg.SetPlatformToken("api:bench", "api-token"); err != nil {
		t.Fatal(err)
	}
	check, err := CheckPlatform(context.Background(), cfg, "api:bench")
	if err != nil || check.Challenges != 1 {
		t.Fatalf("API check=%+v err=%v", check, err)
	}
	session, err := openPlatformFromConfig(context.Background(), cfg, "api:bench")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	discovery, err := session.Discover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(discovery.Tools) < 6 {
		t.Fatalf("API discovery=%+v", discovery)
	}
	batch, err := session.SyncEvents(context.Background(), "", 0, 100)
	if err != nil || len(batch.Events) != 1 || batch.Events[0].Route != "auto_admit" {
		t.Fatalf("initial API events=%+v err=%v", batch, err)
	}
	same, err := session.SyncEvents(context.Background(), batch.Cursor, 0, 100)
	if err != nil || len(same.Events) != 0 {
		t.Fatalf("unchanged snapshot=%+v err=%v", same, err)
	}
	var submitDef = discovery.Tools[0]
	for _, def := range discovery.Tools {
		if def.Name == "submit_flag" {
			submitDef = def
		}
	}
	submitTool, err := session.ProjectTool("api:bench", submitDef)
	if err != nil {
		t.Fatal(err)
	}
	result, err := submitTool.Call(context.Background(), json.RawMessage(`{"unique_code":"web-1","flag":"flag{two}"}`), nil)
	if err != nil || result.IsError || !strings.Contains(result.Flatten(), `"correct_flag_count":2`) {
		t.Fatalf("API submit result=%s err=%v", result.Flatten(), err)
	}
}

func TestPythonSDKPlatformAdapterUsesOfficialPackageBoundary(t *testing.T) {
	root := t.TempDir()
	packageDir := filepath.Join(root, "tsec_benchmark")
	if err := os.Mkdir(packageDir, 0700); err != nil {
		t.Fatal(err)
	}
	const fakeSDK = `class Obj:
    def __init__(self, **values):
        self.__dict__.update(values)
class TSecBenchmark:
    def __init__(self, base_url, token, auto_check_vpn=True):
        self.base_url = base_url
        self.token = token
        self.auto_check_vpn = auto_check_vpn
    def __enter__(self):
        return self
    def __exit__(self, *args):
        return False
    def list_challenges(self):
        return [Obj(unique_code="sdk-1", difficulty="medium", level=2, total_score=200, flag_count=2,
                    correct_flag_count=1, is_completed=False, description=None,
                    container_status="stopped", container_addr=[])]
    def start_challenge(self, unique_code):
        return Obj(unique_code=unique_code, container_addr=["10.0.0.2:9000"])
    def get_hint(self, unique_code):
        return Obj(unique_code=unique_code, hint="sdk hint")
    def submit_flag(self, unique_code, flag):
        return Obj(correct=True, awarded=100, cumulative_score=100, correct_flag_count=2,
                   total_flag_count=2, matched_flag_index=1)
    def close_challenge(self, unique_code):
        return Obj(unique_code=unique_code, closed=True)
`
	if err := os.WriteFile(filepath.Join(packageDir, "__init__.py"), []byte(fakeSDK), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PYTHONPATH", root+string(os.PathListSeparator)+os.Getenv("PYTHONPATH"))
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = settings.Update(cfg, "sdk", func(next *settings.Config) error {
		next.SDKs["local"] = settings.SDKConfig{Python: "python", Endpoint: "https://benchmark.invalid"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = cfg.SetPlatformToken("sdk:local", "sdk-token"); err != nil {
		t.Fatal(err)
	}
	check, err := CheckPlatform(context.Background(), cfg, "sdk:local")
	if err != nil || check.Challenges != 1 {
		t.Fatalf("SDK check=%+v err=%v", check, err)
	}
	session, err := openPlatformFromConfig(context.Background(), cfg, "sdk:local")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	discovery, err := session.Discover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var hintDef = discovery.Tools[0]
	for _, def := range discovery.Tools {
		if def.Name == "request_hint" {
			hintDef = def
		}
	}
	hintTool, err := session.ProjectTool("sdk:local", hintDef)
	if err != nil {
		t.Fatal(err)
	}
	result, err := hintTool.Call(context.Background(), json.RawMessage(`{"unique_code":"sdk-1"}`), nil)
	if err != nil || result.IsError || !strings.Contains(result.Flatten(), "sdk hint") {
		t.Fatalf("SDK hint result=%s err=%v", result.Flatten(), err)
	}
}

func TestAutomaticProjectSelectsAPIAndSeedsControlledBindings(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = settings.Update(cfg, "api", func(next *settings.Config) error {
		next.APIs["bench"] = settings.APIConfig{Endpoint: "https://benchmark.invalid"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = cfg.SetPlatformToken("api:bench", "bench-token"); err != nil {
		t.Fatal(err)
	}
	p, err := project.Create(cfg.Root, "api-auto", "auto")
	if err != nil {
		t.Fatal(err)
	}
	r, err := Open(t.Context(), p, cfg, func(context.Context, agent.Config, agent.LocalTurn) (string, error) {
		return "", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { r.Close(); _ = p.Close() }()
	before, err := r.Options()
	if err != nil {
		t.Fatal(err)
	}
	after := before
	after.Server = "api:bench"
	after.ManualStart = true
	if err = r.SaveOptions(before, after); err != nil {
		t.Fatal(err)
	}
	submission, bound, err := r.submissionBinding("api:bench")
	if err != nil || !bound || submission.Method != "submit_flag" {
		t.Fatalf("seeded submission=%+v bound=%v err=%v", submission, bound, err)
	}
	hint, bound, err := r.hintBinding("api:bench")
	if err != nil || !bound || hint.Method != "request_hint" {
		t.Fatalf("seeded hint=%+v bound=%v err=%v", hint, bound, err)
	}
}
