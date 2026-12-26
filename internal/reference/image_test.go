package reference

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestDeepSeekImageSearchTextToImage(t *testing.T) {
	var got map[string]any
	b := newBackend(Config{}, mockHTTP(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost || req.URL.String() != "https://api.deepseek.com/v1/tools/search" {
			t.Fatalf("unexpected request: %s %s", req.Method, req.URL)
		}
		if req.Header.Get("Authorization") != "Bearer ds-key" || req.Header.Get("Content-Type") != "application/json" {
			t.Fatal("missing DeepSeek authentication")
		}
		if json.NewDecoder(req.Body).Decode(&got) != nil {
			t.Fatal("invalid request JSON")
		}
		return response(200, `{"type":"text_to_image","results":[{"image":{"originurl":"https://img.example.com/poster.png","image_alt":"Poster","url":"https://img.deepseek.com/tmp","thumbnail_url":"https://img.deepseek.com/thumb"},"rerank_score":2.1,"title":"Poster","url":"https://example.com/post","snippet":"short","summary":"long","content":[{"type":"text","text":"body"},{"type":"image","img_url":"https://img.example.com/inline.png","img_alt":"inline"}],"site_name":"Example","site_icon":"https://example.com/icon.ico","date":"2026-06-01T08:00:00+08:00","authority":2}]}`), nil
	}))
	res, err := b.imageSearch(t.Context(), ImageConfig{
		APIKey: "ds-key", Count: 7, NeedContent: true, Type: "text_to_image",
		Query: "DeepSeek V4 poster", OriginalQuestion: "find the poster",
	})
	if err != nil || res.Provider != "DeepSeek Image Search" || res.Type != "text_to_image" || len(res.Items) != 1 {
		t.Fatal(res, err)
	}
	if got["type"] != "text_to_image" || got["query"] != "DeepSeek V4 poster" || got["ori_question"] != "find the poster" || got["count"] != float64(7) || got["need_content"] != true {
		t.Fatal(got)
	}
	if _, ok := got["image"]; ok {
		t.Fatal("text_to_image request carried an image")
	}
	item := res.Items[0]
	if item.PageURL != "https://example.com/post" || item.ImageURL != "https://img.deepseek.com/tmp" || item.OriginURL != "https://img.example.com/poster.png" || item.ThumbnailURL != "https://img.deepseek.com/thumb" || item.ImageAlt != "Poster" || len(item.Content) != 2 || item.Content[1].ImgURL == "" || item.Authority != 2 {
		t.Fatal(item)
	}
}

func TestDeepSeekImageSearchImageToImage(t *testing.T) {
	var got map[string]any
	b := newBackend(Config{}, mockHTTP(func(req *http.Request) (*http.Response, error) {
		if json.NewDecoder(req.Body).Decode(&got) != nil {
			t.Fatal("invalid request JSON")
		}
		return response(200, `{"type":"image_to_image","results":[{"image":{"url":null,"thumbnail_url":null,"image_alt":""},"title":"Match","url":"https://example.com/match","content":[]}]}`), nil
	}))
	res, err := b.imageSearch(t.Context(), ImageConfig{
		APIKey: "ds-key", Type: "image_to_image", ImageURL: "https://example.com/query.png",
		Query: "same style", Region: &ImageRegion{XMin: 0.1, YMin: 0.2, XMax: 0.8, YMax: 0.9},
	})
	if err != nil || res.Type != "image_to_image" || len(res.Items) != 1 || res.Items[0].ImageURL != "" {
		t.Fatal(res, err)
	}
	if got["type"] != "image_to_image" || got["query"] != "same style" || got["count"] != float64(10) || got["need_content"] != false {
		t.Fatal(got)
	}
	image := got["image"].(map[string]any)
	if image["url"] != "https://example.com/query.png" {
		t.Fatal(image)
	}
	region := image["region"].(map[string]any)
	if region["x_min"] != 0.1 || region["x_max"] != 0.8 || region["y_min"] != 0.2 || region["y_max"] != 0.9 {
		t.Fatal(region)
	}

	raw := []byte("fixture-image")
	encoded := base64.StdEncoding.EncodeToString(raw)
	got = nil
	b = newBackend(Config{}, mockHTTP(func(req *http.Request) (*http.Response, error) {
		if json.NewDecoder(req.Body).Decode(&got) != nil {
			t.Fatal("invalid request JSON")
		}
		return response(200, `{"type":"image_to_image","results":[]}`), nil
	}))
	res, err = b.imageSearch(t.Context(), ImageConfig{APIKey: "ds-key", Type: "image_to_image", ImageBase64: encoded})
	if err != nil || res.Query != "" {
		t.Fatal(res, err)
	}
	image = got["image"].(map[string]any)
	if image["base64"] != encoded {
		t.Fatal(image)
	}
	if _, ok := got["query"]; ok {
		t.Fatal("empty auxiliary query should be omitted")
	}
}

func TestDeepSeekImageSearchValidationAndErrors(t *testing.T) {
	b := newBackend(Config{}, nil)
	if _, err := b.imageSearch(t.Context(), ImageConfig{}); err == nil || !strings.Contains(err.Error(), "API Key") {
		t.Fatal(err)
	}
	for _, cfg := range []ImageConfig{
		{APIKey: "k", Count: -1, Query: "x"},
		{APIKey: "k", Count: 51, Query: "x"},
		{APIKey: "k"},
		{APIKey: "k", Query: "   "},
		{APIKey: "k", Type: "unknown", Query: "x"},
		{APIKey: "k", Type: "text_to_image", Query: "x", ImageURL: "https://example.com/a.png"},
		{APIKey: "k", Type: "image_to_image"},
		{APIKey: "k", Type: "image_to_image", ImageURL: "https://example.com/a.png", ImageBase64: "YQ=="},
		{APIKey: "k", Type: "image_to_image", ImageURL: "http://user@example.com/a.png"},
		{APIKey: "k", Type: "image_to_image", ImageBase64: "data:image/png;base64,YQ=="},
		{APIKey: "k", Type: "image_to_image", ImageBase64: "not-base64!"},
		{APIKey: "k", Type: "image_to_image", ImageURL: "https://example.com/a.png", Region: &ImageRegion{XMin: 0.8, XMax: 0.2, YMax: 1}},
		{APIKey: "k", BaseURL: "http://api.deepseek.com", Query: "x"},
	} {
		if _, err := b.imageSearch(t.Context(), cfg); err == nil {
			t.Fatalf("invalid image request accepted: %+v", cfg)
		}
	}
	for code, want := range map[int]string{400: "参数无效", 401: "API Key", 402: "余额", 408: "超时", 413: "48 MiB", 429: "QPS", 503: "暂时不可用", 504: "暂时不可用"} {
		b := newBackend(Config{}, mockHTTP(func(*http.Request) (*http.Response, error) { return response(code, ""), nil }))
		if _, err := b.imageSearch(t.Context(), ImageConfig{APIKey: "k", Query: "x"}); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%d: %v", code, err)
		}
	}
}
