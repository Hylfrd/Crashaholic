package runtime

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func genericProbeRuntime(t *testing.T, endpoint string) *Engine {
	t.Helper()
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = settings.Update(cfg, "api", func(next *settings.Config) error {
		next.APIs["generic"] = settings.APIConfig{
			Endpoint: endpoint, Token: "probe-token-must-not-leak",
			EndpointEnv: "CTF_TEST_GENERIC_PROBE_URL", TokenEnv: "CTF_TEST_GENERIC_PROBE_TOKEN",
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CTF_TEST_GENERIC_PROBE_URL", "")
	t.Setenv("CTF_TEST_GENERIC_PROBE_TOKEN", "")
	p, err := project.Create(cfg.Root, "generic-probe", "auto")
	if err != nil {
		t.Fatal(err)
	}
	r, err := OpenPaused(t.Context(), p, cfg, nil)
	if err != nil {
		_ = p.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		r.Close()
		_ = p.Close()
	})
	return r
}

func TestGenericPlatformProbeSummarizesOpenAPIWithoutCredential(t *testing.T) {
	var authorization, customToken atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet || request.URL.Path != "/openapi.json" {
			http.NotFound(w, request)
			return
		}
		authorization.Store(request.Header.Get("Authorization"))
		customToken.Store(request.Header.Get("X-Service-Key"))
		_ = json.NewEncoder(w).Encode(map[string]any{
			"openapi":                "3.1.0",
			"info":                   map[string]any{"title": "Generic Service", "version": "7.2"},
			"x-max-concurrent-tasks": 4,
			"components": map[string]any{
				"securitySchemes": map[string]any{
					"serviceKey": map[string]any{"type": "apiKey", "in": "header", "name": "X-Service-Key"},
				},
				"schemas": map[string]any{
					"RunRequest": map[string]any{"type": "object", "properties": map[string]any{"command": map[string]any{"type": "string"}}},
				},
			},
			"paths": map[string]any{
				"/items": map[string]any{"get": map[string]any{
					"operationId": "listItems", "summary": "List work items",
					"responses": map[string]any{"200": map[string]any{"description": "ok"}},
				}},
				"/items/{id}/actions/run": map[string]any{"post": map[string]any{
					"operationId": "runItem",
					"parameters":  []any{map[string]any{"name": "id", "in": "path", "required": true, "schema": map[string]any{"type": "string"}}},
					"requestBody": map[string]any{"content": map[string]any{"application/json": map[string]any{"schema": map[string]any{
						"type": "object", "properties": map[string]any{"command": map[string]any{"type": "string"}},
					}}}},
				}},
			},
		})
	}))
	defer server.Close()
	r := genericProbeRuntime(t, server.URL)
	probe, err := r.probeAPIDocumentation(t.Context(), "api:generic")
	if err != nil || !probe.Available || probe.Document == nil {
		t.Fatalf("probe=%+v err=%v", probe, err)
	}
	if probe.Document.Title != "Generic Service" || probe.Document.APIVersion != "7.2" ||
		len(probe.Document.Operations) != 2 || probe.Document.SecuritySchemes["serviceKey"] == nil ||
		probe.Document.Schemas["RunRequest"] == nil ||
		probe.Document.Extensions["x-max-concurrent-tasks"] == nil {
		t.Fatalf("document=%+v", probe.Document)
	}
	if len(probe.Document.SuggestedAuth) != 1 || probe.Document.SuggestedAuth[0].In != "header" ||
		probe.Document.SuggestedAuth[0].Name != "X-Service-Key" || probe.Document.SuggestedAuth[0].Scheme != "serviceKey" {
		t.Fatalf("suggested auth=%+v", probe.Document.SuggestedAuth)
	}
	if got, _ := authorization.Load().(string); got != "" {
		t.Fatalf("probe leaked bearer credential: %q", got)
	}
	if got, _ := customToken.Load().(string); got != "" {
		t.Fatalf("probe guessed and sent custom credential: %q", got)
	}
}

func TestPlatformProbeReturnsDocumentationRequestWhenNoneExists(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	r := genericProbeRuntime(t, server.URL)
	probe, err := r.probeAPIDocumentation(t.Context(), "api:generic")
	if err != nil || probe.Available || probe.Document != nil || !strings.Contains(probe.Guidance, "索要") {
		t.Fatalf("probe=%+v err=%v", probe, err)
	}
}

func TestPlatformProbeToolIsAvailableBeforeProfileExists(t *testing.T) {
	r := genericProbeRuntime(t, "https://generic.invalid")
	main, err := r.P.Session(r.P.Info.MainID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, candidate := range r.platformProfileTools("api:generic", main) {
		found = found || candidate.Name() == "platform_probe"
	}
	if !found {
		t.Fatal("platform_probe is unavailable while the platform profile is missing")
	}
}
