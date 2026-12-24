package reference

import (
	"net/http"
	"strings"
	"testing"
)

func TestBraveImageSearch(t *testing.T) {
	b := newBackend(Config{}, mockHTTP(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.String() == "" || !strings.HasPrefix(req.URL.String(), braveImageEndpoint) {
			t.Fatalf("unexpected endpoint: %s", req.URL)
		}
		q := req.URL.Query()
		if q.Get("q") != `"logo" site:example.com` || q.Get("count") != "37" || q.Get("country") != "ALL" || q.Get("safesearch") != "off" || q.Get("spellcheck") != "false" {
			t.Fatal(q)
		}
		if req.Header.Get("X-Subscription-Token") != "brave-key" {
			t.Fatal("missing Brave key")
		}
		return response(200, `{"results":[{"title":"Logo","url":"https://example.com/page","source":"example.com","page_fetched":"2026-12-20T00:00:00Z","confidence":"high","thumbnail":{"src":"https://imgs.search.brave.com/thumb"},"properties":{"url":"https://example.com/logo.png","width":1200,"height":630}}]}`), nil
	}))
	res, err := b.imageSearch(t.Context(), ImageConfig{APIKey: "brave-key", Count: 37}, `"logo" site:example.com`)
	if err != nil || res.Provider != "Brave Image Search" || len(res.Items) != 1 {
		t.Fatal(res, err)
	}
	item := res.Items[0]
	if item.ImageURL != "https://example.com/logo.png" || item.PageURL != "https://example.com/page" || item.Thumbnail == "" || item.Width != 1200 || item.Height != 630 {
		t.Fatal(item)
	}
}

func TestBraveImageSearchValidation(t *testing.T) {
	b := newBackend(Config{}, nil)
	if _, err := b.imageSearch(t.Context(), ImageConfig{}, "x"); err == nil || !strings.Contains(err.Error(), "API Key") {
		t.Fatal(err)
	}
	for _, cfg := range []ImageConfig{{APIKey: "k", Count: -1}, {APIKey: "k", Count: 201}} {
		if _, err := b.imageSearch(t.Context(), cfg, "x"); err == nil {
			t.Fatal(cfg)
		}
	}
	for code, want := range map[int]string{401: "API Key", 403: "套餐", 429: "QPS"} {
		b := newBackend(Config{}, mockHTTP(func(*http.Request) (*http.Response, error) { return response(code, ""), nil }))
		if _, err := b.imageSearch(t.Context(), ImageConfig{APIKey: "k"}, "x"); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%d: %v", code, err)
		}
	}
}
