package contest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPublicFileBoundaries(t *testing.T) {
	const cdn = "https://example.com"
	const signed = "Expires=1234&Signature=Y%2B%2F%3D&Key-Pair-Id=signer"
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
		case "/signed":
			if r.URL.RawQuery != signed || r.Host != "example.com" || r.TLS == nil || r.TLS.ServerName != "example.com" {
				t.Error("URL signature, Host or TLS server name changed")
			}
			io.WriteString(w, "file")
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
	u, _ := url.Parse(cdn)
	network := fileNetwork{
		lookup: func(ctx context.Context, kind, host string) ([]netip.Addr, error) {
			if kind != "ip" || host != "example.com" {
				t.Error("unexpected lookup")
				return nil, errors.New("not a fixture")
			}
			return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
		},
		dial: func(ctx context.Context, network, target string) (net.Conn, error) {
			if target != "8.8.8.8:443" {
				t.Error("connection not pinned to vetted IP")
				return nil, errors.New("host leaked")
			}
			return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
		},
	}
	t.Setenv("HTTPS_PROXY", "http://proxy.invalid")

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
		b, err := c.fetchFile(t.Context(), meta, limit, network)
		if wantOK {
			if err != nil || string(b) != "file" {
				t.Fatalf("expected public file, got %v", err)
			}
			return
		}
		if err == nil || b != nil {
			t.Fatal("disallowed or incomplete file accepted")
		}
		if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "fixture") || strings.Contains(err.Error(), "http") || strings.Contains(err.Error(), u.Host) {
			t.Fatal("sensitive download error")
		}
	}
	fetch(cdn+"/file", false, 4, true)
	fetch(cdn+"/signed?"+signed, false, 4, true)
	before := hits.Load()
	for _, auth := range []any{nil, true, "false", 0.0} {
		fetch(cdn+"/file", auth, 8, false)
	}
	for _, raw := range []string{cdn + "/file?auth=fixture-credential", cdn + "/file?token=secret%2Dsession", cdn + "/file?x=%66ixture-credential", cdn + "/file#secret", "https://user:secret@" + u.Host + "/file", "/file", "http://" + u.Host + "/file", cdn + "/secret-session", cdn + "/%66ixture-credential", cdn + "/file;password=secret"} {
		fetch(raw, false, 8, false)
	}
	fetch(cdn+"/file", false, 0, false)
	if hits.Load() != before {
		t.Fatal("unsafe request reached server")
	}
	for _, p := range []string{"move", "empty", "partial", "broken", "html", "fake", "error"} {
		before = hits.Load()
		fetch(cdn+"/"+p, false, 80, false)
		if hits.Load() != before+1 {
			t.Fatalf("unexpected request count on %s", p)
		}
	}
	fetch(cdn+"/file", false, 3, false)
	fetch(cdn+"/chunked", false, 4, false)

	fetch(cdn+"/error?"+signed, false, 50, false)
	fetch(srv.URL+"/file", false, 10, false)
}

func TestDownloadPublicFileResumesWithRange(t *testing.T) {
	payload := bytes.Repeat([]byte("0123456789abcdef"), 256<<10) // 4 MiB
	var mu sync.Mutex
	var ranges []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"version-one"`)
		rangeHeader := r.Header.Get("Range")
		if rangeHeader != "" && r.Header.Get("If-Range") == "" {
			t.Error("unconditional partial download")
		}
		mu.Lock()
		ranges = append(ranges, rangeHeader)
		mu.Unlock()
		start := 0
		if rangeHeader != "" {
			spec := strings.TrimPrefix(rangeHeader, "bytes=")
			left, _, ok := strings.Cut(spec, "-")
			if !ok {
				http.Error(w, "bad range", http.StatusBadRequest)
				return
			}
			var err error
			start, err = strconv.Atoi(left)
			if err != nil || start < 0 || start >= len(payload) {
				http.Error(w, "bad range", http.StatusRequestedRangeNotSatisfiable)
				return
			}
			w.Header().Set("Content-Range", "bytes "+strconv.Itoa(start)+"-"+strconv.Itoa(len(payload)-1)+"/"+strconv.Itoa(len(payload)))
			w.WriteHeader(http.StatusPartialContent)
		} else {
			w.WriteHeader(http.StatusOK)
		}
		for pos := start; pos < len(payload); pos += 64 << 10 {
			end := pos + 64<<10
			if end > len(payload) {
				end = len(payload)
			}
			if _, err := w.Write(payload[pos:end]); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				return
			case <-time.After(time.Millisecond):
			}
		}
	}))
	defer srv.Close()
	network := fileNetwork{
		lookup: func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
		},
		dial: func(ctx context.Context, networkName, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, networkName, srv.Listener.Addr().String())
		},
	}
	c := &Client{http: srv.Client()}
	target := filepath.Join(t.TempDir(), "payload.part")
	ctx, cancel := context.WithCancel(t.Context())
	_, err := c.downloadPublicFile(ctx, "https://example.com/resume", target, network, func(offset, _ int64) {
		if offset >= 64<<10 {
			cancel()
		}
	})
	if err == nil {
		t.Fatal("cancelled first transfer unexpectedly completed")
	}
	st, statErr := os.Stat(target)
	if statErr != nil || st.Size() <= 0 || st.Size() >= int64(len(payload)) {
		t.Fatalf("partial transfer size=%v err=%v", func() int64 {
			if st == nil {
				return -1
			}
			return st.Size()
		}(), statErr)
	}
	firstSize := st.Size()
	result, err := c.downloadPublicFile(t.Context(), "https://example.com/resume", target, network, nil)
	if err != nil || !result.Complete || result.Offset != int64(len(payload)) {
		t.Fatalf("resume result=%+v err=%v", result, err)
	}
	data, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(data, payload) {
		t.Fatalf("resumed payload mismatch: bytes=%d err=%v", len(data), err)
	}
	// Simulate an old prefix left by another revision. An origin returning
	// 206 for the wrong entity must not be allowed to splice revisions.
	if err := os.WriteFile(target, []byte("old prefix"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target+".etag", []byte(`"other"`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.downloadPublicFile(t.Context(), "https://example.com/resume", target, network, nil); err == nil {
		t.Fatal("accepted a partial response from a different entity")
	}
	if _, err := c.downloadPublicFile(t.Context(), "https://example.com/resume", target, network, nil); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(target); err != nil || !bytes.Equal(data, payload) {
		t.Fatalf("full restart failed: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(ranges) != 4 || ranges[3] != "" || ranges[0] != "" || ranges[1] != "bytes="+strconv.FormatInt(firstSize, 10)+"-" {
		t.Fatalf("range requests=%q firstSize=%d", ranges, firstSize)
	}
}

func TestPublicFileRejectsSpecialAddresses(t *testing.T) {
	private := []string{"127.0.0.1", "0.0.0.0", "0.7.6.5", "10.1.2.3", "100.64.3.2", "169.254.169.254", "172.16.0.1", "192.0.2.2", "192.168.1.3", "198.18.0.1", "198.51.100.1", "203.0.113.4", "224.0.0.1", "245.1.1.1", "255.255.255.255", "::", "::1", "::ffff:127.0.0.1", "fc00::1", "fe80::1", "ff02::1", "64:ff9b::a00:1", "2001:db8::1", "2002:7f00:1::1", "3fff::4"}
	network := fileNetwork{dial: func(context.Context, string, string) (net.Conn, error) {
		t.Error("special-use address reached socket")
		return nil, errors.New("not a fixture")
	}}
	for _, address := range private {
		network.lookup = func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("2606:4700:4700::1111"), netip.MustParseAddr(address)}, nil
		}
		for _, host := range []string{address, "mixed.test"} {
			if _, err := network.dialPublic(t.Context(), "tcp", net.JoinHostPort(host, "443")); err == nil {
				t.Errorf("unsafe address %s", address)
			}
		}
	}
}

func TestPublicFileRechecksDNSOnNewDial(t *testing.T) {
	lookups, dials := 0, 0
	network := fileNetwork{
		lookup: func(context.Context, string, string) ([]netip.Addr, error) {
			lookups++
			if lookups == 1 {
				return []netip.Addr{netip.MustParseAddr("2606:4700:4700::1111")}, nil
			}
			return []netip.Addr{netip.MustParseAddr("10.0.0.1")}, nil
		},
		dial: func(_ context.Context, _ string, target string) (net.Conn, error) {
			dials++
			if target != "[2606:4700:4700::1111]:443" {
				t.Error("unvalidated host")
			}
			return nil, errors.New("simulated socket failure")
		},
	}
	for range 2 {
		_, _ = network.dialPublic(t.Context(), "tcp", "cdn.test:443")
	}
	if lookups != 2 || dials != 1 {
		t.Fatalf("lookups=%d dials=%d", lookups, dials)
	}
}

// A local CONNECT proxy routes a simulated public address to a local TLS
// fixture. Neither the CDN nor the proxy receives the MCP credential.
func TestPublicFileProxy(t *testing.T) {
	var hits atomic.Int32
	cdn := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "example.com" || r.TLS.ServerName != "example.com" || r.URL.RawQuery != "signed=yes" || r.Header.Get("Authorization") != "" || r.Header.Get("Proxy-Authorization") != "" {
			t.Error("incorrect CDN identity or credentials")
		}
		io.WriteString(w, "payload")
	}))
	defer cdn.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Method != "CONNECT" || r.Host != "8.8.8.8:443" || r.Header.Get("Authorization") != "" {
			t.Error("proxy did not receive a vetted numeric destination")
			w.WriteHeader(403)
			return
		}
		target, err := net.Dial("tcp", cdn.Listener.Addr().String())
		if err != nil {
			t.Error(err)
			return
		}
		defer target.Close()
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n")
		go io.Copy(target, conn)
		io.Copy(conn, target)
	}))
	defer proxy.Close()
	p, _ := url.Parse(proxy.URL)
	netcfg := fileNetwork{proxy: http.ProxyURL(p), dial: (&net.Dialer{}).DialContext, lookup: func(_ context.Context, _, host string) ([]netip.Addr, error) {
		if host != "example.com" {
			t.Errorf("unexpected lookup for %q", host)
		}
		return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
	}}
	c := &Client{http: cdn.Client(), token: "fixture-mcp-token"}
	meta := map[string]any{"download_url": "https://example.com/file?signed=yes", "requires_auth": false}
	b, e := c.fetchFile(t.Context(), meta, 4096, netcfg)
	if e != nil || string(b) != "payload" {
		t.Fatal("proxied file", e)
	}
	meta["download_url"] = "https://127.0.0.1/file"
	if _, e = c.fetchFile(t.Context(), meta, 4096, netcfg); e == nil || hits.Load() != 1 {
		t.Fatal("private target sent to proxy")
	}
}
