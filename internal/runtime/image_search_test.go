package runtime

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func TestDeepSeekImageSearchToolModes(t *testing.T) {
	var mu sync.Mutex
	var requests []map[string]any
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Errorf("bad image search request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if req.Header.Get("Authorization") != "Bearer image-test-key" {
			t.Errorf("missing DeepSeek image search authentication")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		requests = append(requests, body)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"type": body["type"],
			"results": []any{map[string]any{
				"image": map[string]any{
					"originurl": "https://img.example.com/original.png", "image_alt": "flag poster",
					"url": "https://img.deepseek.com/temporary", "thumbnail_url": "https://img.deepseek.com/thumb",
				},
				"rerank_score": 2.2, "title": "Poster", "url": "https://example.com/post",
				"snippet": "short", "summary": "long", "content": []any{}, "site_name": "Example", "authority": 2,
			}},
		})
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
		next.Search.ImageEnabled = true
		next.Search.ImageCount = 7
		next.Search.NeedContent = false
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := settings.SetDeepSeekSearchKey(cfg.Root, cfg.Search.BaseURL, "image-test-key"); err != nil {
		t.Fatal(err)
	}
	p, err := project.Create(cfg.Root, "image-search", "manual")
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
	call := func(input map[string]any) string {
		t.Helper()
		raw, _ := json.Marshal(input)
		result, err := r.imageSearch().Call(t.Context(), raw, nil)
		if err != nil || result.IsError {
			t.Fatalf("image_search failed: err=%v result=%s", err, result.Flatten())
		}
		return result.Flatten()
	}

	out := call(map[string]any{"query": "flag poster site:example.com"})
	if !strings.Contains(out, "DeepSeek Image Search") || !strings.Contains(out, "https://img.deepseek.com/temporary") || !strings.Contains(out, "origin_url") {
		t.Fatalf("text-to-image response: %s", out)
	}
	call(map[string]any{"image_url": "https://example.com/query.png", "query": "same style", "region": `{"x_min":0.1,"y_min":0.2,"x_max":0.8}`})
	call(map[string]any{"image_base64": "Zml4dHVyZQ=="})

	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 3 {
		t.Fatalf("requests=%d", len(requests))
	}
	first := requests[0]
	if first["type"] != "text_to_image" || first["query"] != "flag poster site:example.com" || first["count"] != float64(7) || first["need_content"] != false {
		t.Fatalf("text-to-image request: %v", first)
	}
	if _, ok := first["image"]; ok {
		t.Fatalf("text-to-image request carried image: %v", first)
	}
	second := requests[1]
	if second["type"] != "image_to_image" || second["query"] != "same style" {
		t.Fatalf("image-to-image request: %v", second)
	}
	image := second["image"].(map[string]any)
	if image["url"] != "https://example.com/query.png" {
		t.Fatalf("image url: %v", image)
	}
	region := image["region"].(map[string]any)
	if region["x_min"] != 0.1 || region["y_min"] != 0.2 || region["x_max"] != 0.8 || region["y_max"] != float64(1) {
		t.Fatalf("region defaults: %v", region)
	}
	third := requests[2]
	image = third["image"].(map[string]any)
	if third["type"] != "image_to_image" || image["base64"] != "Zml4dHVyZQ==" {
		t.Fatalf("base64 image-to-image request: %v", third)
	}
	if _, ok := third["query"]; ok {
		t.Fatalf("empty auxiliary query was sent: %v", third)
	}
}
