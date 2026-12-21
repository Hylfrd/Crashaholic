package contest

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPublicFileBoundaries(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Method != "GET" {
			t.Error("unexpected method")
		}
		for _, header := range []string{"Authorization", "Cookie", "Mcp-Session-Id", "MCP-Protocol-Version", "Proxy-Authorization", "Referer"} {
			if r.Header.Get(header) != "" {
				t.Errorf("%s leaked", header)
			}
		}
		switch r.URL.Path {
		case "/move":
			http.Redirect(w, r, "/file", http.StatusFound)
		case "/empty":
			w.WriteHeader(http.StatusOK)
		case "/partial":
			w.WriteHeader(http.StatusPartialContent)
			io.WriteString(w, "file")
		case "/broken":
			w.Header().Set("Content-Length", "8")
			io.WriteString(w, "file")
		case "/chunked":
			w.(http.Flusher).Flush()
			io.WriteString(w, "too much data")
		case "/html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, "login")
		case "/fake":
			w.Header().Set("Content-Type", "application/octet-stream")
			io.WriteString(w, "\uFEFF  <html>error</html>")
		case "/error":
			http.Error(w, "secret-response", http.StatusBadRequest)
		default:
			io.WriteString(w, "file")
		}
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	client := srv.Client()
	client.Jar, _ = cookiejar.New(nil)
	client.Jar.SetCookies(u, []*http.Cookie{{Name: "session", Value: "fixture"}})
	c := &Client{cfg: Config{URL: srv.URL + "/mcp?private=secret"}, http: client, token: "fixture-credential", sid: "secret-session"}
	fetch := func(raw string, auth any, limit int, wantOK bool) {
		t.Helper()
		meta := map[string]any{"download_url": raw}
		if auth != nil {
			meta["requires_auth"] = auth
		}
		b, err := c.publicFile(t.Context(), meta, limit)
		if wantOK {
			if err != nil || string(b) != "file" {
				t.Fatalf("expected public file, got %v", err)
			}
			return
		}
		if err == nil || b != nil {
			t.Fatal("disallowed or incomplete file accepted")
		}
		if strings.HasPrefix(err.Error(), "未允许附件来源 ") && err.Error() == "未允许附件来源 "+srv.URL {
			return
		}
		if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "fixture") || strings.Contains(err.Error(), "http") || strings.Contains(err.Error(), u.Host) {
			t.Fatal("sensitive download error")
		}
	}
	fetch(srv.URL+"/file", false, 4, true)
	before := hits.Load()
	for _, auth := range []any{nil, true, "false", 0.0} {
		fetch(srv.URL+"/file", auth, 8, false)
	}
	for _, raw := range []string{srv.URL + "/file?token=secret", srv.URL + "/file#secret", "https://user:secret@" + u.Host + "/file", "/file", "http://" + u.Host + "/file", srv.URL + "/secret-session", srv.URL + "/%66ixture-credential", srv.URL + "/file;password=secret"} {
		fetch(raw, false, 8, false)
	}
	fetch(srv.URL+"/file", false, 0, false)
	if hits.Load() != before {
		t.Fatal("unsafe request reached server")
	}
	for _, p := range []string{"move", "empty", "partial", "broken", "html", "fake", "error"} {
		before = hits.Load()
		fetch(srv.URL+"/"+p, false, 80, false)
		if hits.Load() != before+1 {
			t.Fatalf("unexpected request count on %s", p)
		}
	}
	fetch(srv.URL+"/file", false, 3, false)
	fetch(srv.URL+"/chunked", false, 4, false)

	// Cross-port requests require an exact configured origin.
	c.cfg.URL = "https://127.0.0.1:1/mcp"
	before = hits.Load()
	c.cfg.FileOrigins = []string{srv.URL + "/file", srv.URL + "/", srv.URL + "?secret"}
	fetch(srv.URL+"/file", false, 8, false)
	if hits.Load() != before {
		t.Fatal("invalid origin enabled a different port")
	}
	c.cfg.FileOrigins = []string{srv.URL}
	fetch(srv.URL+"/file", false, 8, true)
	c.cfg.URL = "http://127.0.0.1:1/mcp"
	fetch(srv.URL+"/file", false, 8, false)
}

func TestPublicFileOrigins(t *testing.T) {
	for _, raw := range []string{"https://example.test", "https://example.test:443", "https://[::1]:8443"} {
		if !ValidFileOrigin(raw) {
			t.Errorf("valid origin rejected %s", raw)
		}
	}
	for _, raw := range []string{"", "*", "https://*.example.test", "https://example.test/", "http://example.test", "https://example.test:0", "https://example.test:65536", "https://example.test#", "https://u:p@example.test", "https://example.test?x", "https://example.test/path"} {
		if ValidFileOrigin(raw) {
			t.Errorf("invalid origin accepted %s", raw)
		}
	}
}
