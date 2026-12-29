package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/reference"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func TestProjectSearchPermission(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, err := project.Create(cfg.Root, "settings", "manual")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	var current agent.LocalTurn
	run := func(_ context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		current = v
		return "", nil
	}
	rt, err := OpenPaused(t.Context(), p, cfg, run)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { rt.Close() }()
	get := func(role string) (tool.CoreTool, tool.CoreTool) {
		t.Helper()
		s := project.Session{ID: role + "-fixture", Role: role}
		v := agent.LocalTurn{Role: role, Tools: rt.tools(s)}
		if _, e := rt.runTurn(t.Context(), agent.Config{}, v, s, "user:fixture", ""); e != nil {
			t.Fatal(e)
		}
		var found, image tool.CoreTool
		for _, f := range current.Tools {
			if f.Name() == "web_search" {
				found = f
			}
			if f.Name() == "image_search" {
				image = f
			}
			if role == "main" && (f.Name() == "bash" || strings.HasPrefix(f.Name(), "task_")) {
				t.Fatal("execution tool exposed to Main")
			}
		}
		if (found != nil) != strings.Contains(current.Prompt, "web_search(query)") || (image != nil) != strings.Contains(current.Prompt, "image_search ") {
			t.Fatal("prompt inconsistent with permissions")
		}
		return found, image
	}
	before, err := rt.Options()
	web, image := get("main")
	if err != nil || before.WebSearch || web != nil || image != nil {
		t.Fatal("search unexpectedly enabled")
	}
	on := before
	on.WebSearch = true
	if e := rt.SaveOptions(before, on); e != nil {
		t.Fatal(e)
	}
	rt.Close()
	rt, err = OpenPaused(t.Context(), p, cfg, run)
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"main", "triage", "command", "solver", "writeup"} {
		web, image := get(role)
		if web == nil || image != nil {
			t.Fatalf("search unavailable: %s", role)
		}
	}
	stale, _ := get("solver")
	cfg, err = settings.Update(cfg, "search", func(next *settings.Config) error {
		next.Search.ImageEnabled = true
		return nil
	})
	checkTest(t, err)
	_, image = get("solver")
	if image == nil {
		t.Fatal("enabled image search was not exposed")
	}
	cfg, err = settings.Update(cfg, "search", func(next *settings.Config) error {
		next.Search.TextEnabled = false
		return nil
	})
	checkTest(t, err)
	web, image = get("solver")
	if web != nil || image == nil {
		t.Fatal("search toggles were not applied independently")
	}
	if e := rt.SaveOptions(on, before); e != nil {
		t.Fatal(e)
	}
	got, e := stale.Call(t.Context(), json.RawMessage(`{"query":"Unicode"}`), nil)
	if e != nil || !got.IsError || !strings.Contains(got.Flatten(), "关闭") {
		t.Fatal("stale tool still enabled")
	}
}

func checkTest(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestWebSearchIsSnippetFirstWithReadableStoredResponse(t *testing.T) {
	var mu sync.Mutex
	var requests []map[string]any
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Errorf("bad search request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		requests = append(requests, body)
		mu.Unlock()
		results := make([]map[string]any, 0, 6)
		for i := 0; i < 6; i++ {
			snippetText := "short snippet"
			if i == 0 {
				snippetText = strings.Repeat("s", 200)
			}
			results = append(results, map[string]any{
				"title": fmt.Sprintf("result-%d", i), "url": fmt.Sprintf("https://example.com/%d", i),
				"snippet": snippetText, "summary": "bounded summary",
				"content": strings.Repeat("C", 6000), "site_name": "Example",
				"date": "2026-12-20", "authority": 7, "rerank_score": 0.9,
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	}))
	defer srv.Close()
	oldTransport := http.DefaultTransport
	http.DefaultTransport = srv.Client().Transport
	defer func() { http.DefaultTransport = oldTransport }()

	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = settings.Update(cfg, "search", func(next *settings.Config) error {
		next.Search.BaseURL = srv.URL
		next.Search.Count = 6
		next.Search.NeedContent = false
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := settings.SetDeepSeekSearchKey(cfg.Root, cfg.Search.BaseURL, "search-test-key"); err != nil {
		t.Fatal(err)
	}
	p, err := project.Create(cfg.Root, "search", "manual")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	r, err := OpenPaused(t.Context(), p, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	before, err := r.Options()
	if err != nil {
		t.Fatal(err)
	}
	after := before
	after.WebSearch = true
	if err := r.SaveOptions(before, after); err != nil {
		t.Fatal(err)
	}

	call := func(toolName string, input map[string]any) map[string]any {
		t.Helper()
		var selected tool.CoreTool
		switch toolName {
		case "web_search":
			selected = r.webSearch()
		case "read_web_result":
			selected = r.readWebResultTool()
		default:
			t.Fatalf("missing tool %s", toolName)
		}
		raw, _ := json.Marshal(input)
		result, err := selected.Call(t.Context(), raw, nil)
		if err != nil || result.IsError {
			t.Fatalf("%s failed: err=%v result=%s", toolName, err, result.Flatten())
		}
		var out map[string]any
		if json.Unmarshal([]byte(result.Flatten()), &out) != nil {
			t.Fatalf("non-object %s result: %s", toolName, result.Flatten())
		}
		return out
	}

	snippet := call("web_search", map[string]any{"query": "osint"})
	if snippet["content_returned"] != false || snippet["count"] != float64(6) {
		t.Fatalf("snippet-first response: %+v", snippet)
	}
	items, _ := snippet["items"].([]any)
	if len(items) != 6 {
		t.Fatalf("items=%d", len(items))
	}
	for i, raw := range items {
		item := raw.(map[string]any)
		if _, leaked := item["content"]; leaked {
			t.Fatal("default search response included page content")
		}
		if item["index"] != float64(i+1) {
			t.Fatalf("compact index=%v, want %d", item["index"], i+1)
		}
		wantPreview := "short snippet"
		if i == 0 {
			wantPreview = strings.Repeat("s", 160) + "…"
		}
		if item["preview"] != wantPreview || item["source"] != "Example" || item["published_at"] != "2026-12-20" {
			t.Fatalf("compact preview lost required fields: %+v", item)
		}
		for _, omitted := range []string{"content", "score", "authority", "snippet", "summary"} {
			if _, leaked := item[omitted]; leaked {
				t.Fatalf("snippet mode retained redundant %q: %+v", omitted, item)
			}
		}
	}
	if snippet["preview_only"] != true || snippet["read_tool"] != "read_web_result" {
		t.Fatalf("snippet response is not marked preview-only: %+v", snippet)
	}
	ref, _ := snippet["search_ref"].(string)
	if ref == "" {
		t.Fatal("search response was not persisted")
	}
	mu.Lock()
	first := requests[0]
	mu.Unlock()
	if first["count"] != float64(6) || first["need_content"] != false {
		t.Fatalf("snippet request=%v", first)
	}
	cachedSnippet := call("web_search", map[string]any{"query": "osint"})
	if cachedSnippet["cache_hit"] != true || cachedSnippet["search_ref"] != ref {
		t.Fatalf("exact query cache miss: %+v", cachedSnippet)
	}
	mu.Lock()
	if len(requests) != 1 {
		t.Fatalf("identical query reached provider %d times", len(requests))
	}
	mu.Unlock()

	rawPage, err := r.readWebResultTool().Call(t.Context(), json.RawMessage(`{"search_ref":"`+ref+`","byte_offset":0}`), nil)
	if err != nil || rawPage.IsError || len(rawPage.Content) != 2 || !strings.Contains(rawPage.Content[0].Text, ref) || !strings.Contains(rawPage.Content[1].Text, "CCCC") || !strings.Contains(rawPage.Content[1].Text, "authority") || !strings.Contains(rawPage.Content[1].Text, "score") {
		t.Fatalf("stored raw response unavailable: %v %s", err, rawPage.Flatten())
	}

	withContent := call("web_search", map[string]any{"query": "osint", "detail": "page"})
	if withContent["content_returned"] != true || withContent["count"] != float64(2) {
		t.Fatalf("page response: %+v", withContent)
	}
	mu.Lock()
	last := requests[len(requests)-1]
	mu.Unlock()
	if last["count"] != float64(2) || last["need_content"] != true {
		t.Fatalf("page request=%v", last)
	}
	cachedPage := call("web_search", map[string]any{"query": "osint", "detail": "page"})
	if cachedPage["cache_hit"] != true {
		t.Fatalf("page result was not cached: %+v", cachedPage)
	}
	mu.Lock()
	if len(requests) != 2 {
		t.Fatalf("identical page query reached provider %d times", len(requests))
	}
	mu.Unlock()

	cfg, err = settings.Update(cfg, "search", func(next *settings.Config) error {
		next.Search.NeedContent = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defaultPage := call("web_search", map[string]any{"query": "default-page"})
	if defaultPage["content_returned"] != true || defaultPage["count"] != float64(2) {
		t.Fatalf("NeedContent default was not honored: %+v", defaultPage)
	}
	mu.Lock()
	last = requests[len(requests)-1]
	mu.Unlock()
	if last["need_content"] != true || last["count"] != float64(2) {
		t.Fatalf("default page request=%v", last)
	}
	forcedSnippet := call("web_search", map[string]any{"query": "default-page", "detail": "snippet"})
	if forcedSnippet["content_returned"] != false || forcedSnippet["preview_only"] != true || forcedSnippet["count"] != float64(6) {
		t.Fatalf("explicit snippet did not override NeedContent: %+v", forcedSnippet)
	}
	mu.Lock()
	last = requests[len(requests)-1]
	mu.Unlock()
	if last["need_content"] != false || last["count"] != float64(6) {
		t.Fatalf("forced snippet request=%v", last)
	}
}

func TestWebSearchCacheExpires(t *testing.T) {
	key := webSearchCacheKey("cache-test", "https://example.invalid", "key", "query", "", "snippet", 6, false)
	webSearchCache.Lock()
	webSearchCache.entries[key] = webSearchCacheEntry{
		response: reference.Response{Provider: "cached", Query: "query"},
		expires:  time.Now().Add(-time.Second),
	}
	webSearchCache.Unlock()
	t.Cleanup(func() {
		webSearchCache.Lock()
		delete(webSearchCache.entries, key)
		webSearchCache.Unlock()
	})
	response, hit, err := cachedWebSearch(t.Context(), key, func() (reference.Response, error) {
		return reference.Response{Provider: "fresh", Query: "query"}, nil
	})
	if err != nil || hit || response.Provider != "fresh" {
		t.Fatalf("expired cache response=%+v hit=%v err=%v", response, hit, err)
	}
	response, hit, err = cachedWebSearch(t.Context(), key, func() (reference.Response, error) {
		t.Fatal("fresh cache entry called provider")
		return reference.Response{}, nil
	})
	if err != nil || !hit || response.Provider != "fresh" {
		t.Fatalf("fresh cache response=%+v hit=%v err=%v", response, hit, err)
	}
}
