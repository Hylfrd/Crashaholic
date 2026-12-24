package reference

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type mockHTTP func(*http.Request) (*http.Response, error)

func (f mockHTTP) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}

func TestDeepSeekSearchRequestAndResponse(t *testing.T) {
	var got map[string]any
	b := newBackend(Config{APIKey: "ds-key", Count: 7, NeedContent: true}, mockHTTP(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost || req.URL.String() != "https://api.deepseek.com/v1/tools/search" {
			t.Fatalf("unexpected request: %s %s", req.Method, req.URL)
		}
		if req.Header.Get("Authorization") != "Bearer ds-key" || req.Header.Get("Content-Type") != "application/json" {
			t.Fatal("missing DeepSeek authentication")
		}
		if json.NewDecoder(req.Body).Decode(&got) != nil {
			t.Fatal("invalid request JSON")
		}
		return response(200, `{"results":[{"rerank_score":2.4,"title":"Result","url":"https://example.com/a","snippet":"short","summary":"long summary","content":"page body","site_name":"Example","date":"2026-06-01T00:00:00+00:00","authority":3,"site_icon":null}]}`), nil
	}))
	res, err := b.search(t.Context(), `site:example.com "exact phrase" OSINT username`, "original question")
	if err != nil || res.Provider != "DeepSeek Search" || len(res.Items) != 1 {
		t.Fatal(res, err)
	}
	if got["query"] != `site:example.com "exact phrase" OSINT username` || got["ori_question"] != "original question" || got["count"] != float64(7) || got["need_content"] != true {
		t.Fatal(got)
	}
	item := res.Items[0]
	if item.Title != "Result" || item.Summary != "long summary" || item.Content != "page body" || item.Source != "Example" || item.Authority != 3 {
		t.Fatal(item)
	}
}

func TestDeepSeekValidationAndErrors(t *testing.T) {
	if _, err := newBackend(Config{}, nil).search(t.Context(), "x", ""); err == nil || !strings.Contains(err.Error(), "API Key") {
		t.Fatal(err)
	}
	b := newBackend(Config{APIKey: "k"}, mockHTTP(func(*http.Request) (*http.Response, error) {
		return response(429, `{"error":{"message":"rate limit"}}`), nil
	}))
	if _, err := b.search(t.Context(), "x", ""); err == nil || !strings.Contains(err.Error(), "QPS") {
		t.Fatal(err)
	}
	for _, query := range []string{"", "   ", strings.Repeat("a", 10001)} {
		if _, err := newBackend(Config{APIKey: "k"}, nil).search(t.Context(), query, ""); err == nil {
			t.Fatalf("invalid query accepted: %q", query[:min(len(query), 20)])
		}
	}
	for _, base := range []string{"http://api.deepseek.com", "https://user@api.deepseek.com", "https://api.deepseek.com/v1/tools/search"} {
		if _, err := newBackend(Config{APIKey: "k", BaseURL: base}, nil).search(t.Context(), "x", ""); err == nil {
			t.Fatalf("invalid base accepted: %s", base)
		}
	}
}

func TestDeepSeekStatusMappingAndBounds(t *testing.T) {
	for code, want := range map[int]string{400: "参数无效", 401: "API Key", 402: "余额", 429: "QPS", 504: "不可用"} {
		b := newBackend(Config{APIKey: "k"}, mockHTTP(func(*http.Request) (*http.Response, error) { return response(code, ""), nil }))
		if _, err := b.search(t.Context(), "x", ""); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%d: %v", code, err)
		}
	}
	b := newBackend(Config{APIKey: "k", Count: 50}, mockHTTP(func(req *http.Request) (*http.Response, error) {
		var body map[string]any
		_ = json.NewDecoder(req.Body).Decode(&body)
		if body["count"] != float64(50) || body["need_content"] != false {
			t.Fatal(body)
		}
		return response(200, `{"results":[]}`), nil
	}))
	res, err := b.search(t.Context(), "x", "")
	if err != nil || len(res.Items) != 0 {
		t.Fatal(res, err)
	}
}
