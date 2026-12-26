package reference

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFetchDocuments(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			http.Redirect(w, r, "/docs/index", 302)
		case "/docs/index":
			w.Header().Set("Content-Type", "text/html; charset=gbk")
			io.WriteString(w, "<title>\xd6\xd0\xce\xc4</title><main><a href='more'>docs</a></main>")
		case "/file":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			io.WriteString(w, "{\n  \"text\": \"测试\"\n}")
		case "/loop":
			http.Redirect(w, r, "/loop", 302)
		case "/downgrade":
			http.Redirect(w, r, "http://example.org/", 302)
		case "/huge":
			w.Header().Set("Content-Type", "text/plain")
			w.(http.Flusher).Flush()
			io.WriteString(w, strings.Repeat("x", maxPageBytes+1))
		case "/bin":
			w.Header().Set("Content-Type", "application/pdf")
			fmt.Fprint(w, "%PDF")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	read := func(ctx context.Context, path string) (Page, error) {
		return fetch(ctx, srv.URL+path, "markdown", srv.Client().Transport)
	}
	p, err := read(t.Context(), "/")
	if err != nil || p.Title != "中文" || p.URL != srv.URL+"/docs/index" || !strings.Contains(p.Content, srv.URL+"/docs/more") {
		t.Fatalf("redirect and encoding: %+v err=%v", p, err)
	}
	p, err = read(t.Context(), "/file")
	if err != nil || p.Format != "text" || !p.NoCache || p.Content != "{\n  \"text\": \"测试\"\n}" {
		t.Fatalf("text: %+v err=%v", p, err)
	}
	for path, want := range map[string]string{"/loop": "重定向", "/huge": "64 MiB", "/bin": "二进制", "/missing": "404"} {
		if _, err := read(t.Context(), path); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", path, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := read(ctx, "/file"); err != context.Canceled {
		t.Fatal(err)
	}
}
