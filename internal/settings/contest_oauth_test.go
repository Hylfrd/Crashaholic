package settings

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"
)

func TestContestOAuthRoundTrip(t *testing.T) {
	var verifierChallenge, registeredURI atomic.Value
	var codeCalls, refreshCalls atomic.Int32
	var revoked atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := "http://" + r.Host
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "" {
			t.Error("unexpected credential on public client request")
		}
		switch r.URL.Path {
		case "/mcp":
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/resource", scope="read"`, origin))
			w.WriteHeader(http.StatusUnauthorized)
		case "/resource":
			fmt.Fprintf(w, `{"resource":"%s/mcp","authorization_servers":["%s"]}`, origin, origin)
		case "/.well-known/oauth-authorization-server":
			fmt.Fprintf(w, `{"issuer":"%s","authorization_endpoint":"%s/auth","registration_endpoint":"%s/register","token_endpoint":"%s/token","code_challenge_methods_supported":["S256"],"scopes_supported":["read","offline_access"],"authorization_response_iss_parameter_supported":true}`, origin, origin, origin, origin)
		case "/register":
			var m struct {
				Auth string   `json:"token_endpoint_auth_method"`
				URIs []string `json:"redirect_uris"`
			}
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&m) != nil || m.Auth != "none" || len(m.URIs) != 1 || !strings.HasPrefix(m.URIs[0], "http://127.0.0.1:") {
				t.Error("bad public registration")
				w.WriteHeader(400)
				return
			}
			registeredURI.Store(m.URIs[0])
			w.WriteHeader(201)
			fmt.Fprint(w, `{"client_id":"public-client","token_endpoint_auth_method":"none"}`)
		case "/token":
			if r.Method != "POST" || r.ParseForm() != nil || r.Form.Get("client_id") != "public-client" || r.Form.Has("client_secret") {
				t.Error("invalid token request")
				w.WriteHeader(400)
				return
			}
			switch r.Form.Get("grant_type") {
			case "authorization_code":
				codeCalls.Add(1)
				if r.Form.Get("redirect_uri") != registeredURI.Load() || r.Form.Get("code") != "one-use-code" || r.Form.Get("resource") != origin+"/mcp" || oauth2.S256ChallengeFromVerifier(r.Form.Get("code_verifier")) != verifierChallenge.Load() {
					t.Error("exchange did not match browser request")
					w.WriteHeader(400)
					return
				}
				fmt.Fprint(w, `{"access_token":"access-before","token_type":"Bearer","refresh_token":"first-refresh","expires_in":3600}`)
			case "refresh_token":
				refreshCalls.Add(1)
				if revoked.Load() {
					if r.Form.Get("refresh_token") != "next-refresh" {
						t.Error("rotated refresh token lost")
					}
					w.WriteHeader(400)
					fmt.Fprint(w, `{"error":"invalid_grant","error_description":"private-detail"}`)
					return
				}
				if r.Form.Get("refresh_token") != "first-refresh" {
					t.Error("wrong refresh token")
				}
				fmt.Fprint(w, `{"access_token":"access-after","token_type":"Bearer","refresh_token":"next-refresh","expires_in":3600}`)
			default:
				t.Error("unexpected grant")
				w.WriteHeader(400)
			}
		default:
			t.Error("unexpected path")
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	origin := srv.URL
	endpoint := origin + "/mcp"
	c, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c, err = Update(c, "mcp", func(next *Config) error { next.Servers["demo"] = contest.Config{URL: endpoint}; return nil })
	if err != nil {
		t.Fatal(err)
	}
	present := func(target string) error {
		u, e := url.Parse(target)
		if e != nil {
			return e
		}
		q := u.Query()
		if u.Path != "/auth" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("resource") != endpoint || q.Get("client_id") != "public-client" || len(q.Get("state")) < 20 || q.Get("redirect_uri") != registeredURI.Load() || q.Get("scope") != "read" || q.Has("code_verifier") {
			t.Fatal("unexpected browser request")
		}
		verifierChallenge.Store(q.Get("code_challenge"))
		for _, good := range []bool{false, true} {
			state := q.Get("state")
			if !good {
				state = "wrong"
			}
			query := url.Values{"code": {"one-use-code"}, "state": {state}, "iss": {origin}}
			res, e := http.Get(q.Get("redirect_uri") + "?" + query.Encode())
			if e != nil {
				return e
			}
			res.Body.Close()
			if (res.StatusCode == 200) != good {
				t.Fatal("untrusted callback accepted or real callback rejected")
			}
		}
		return nil
	}
	var stages []string
	if err = c.AuthorizeContestWithProgress(t.Context(), "demo", present, func(stage string) { stages = append(stages, stage) }); err != nil || codeCalls.Load() != 1 {
		t.Fatalf("authorization failed: %v", err)
	}
	trace := strings.Join(stages, " / ")
	for _, stage := range []string{"检查 MCP", "资源元数据", "授权服务器", "验证授权地址", "注册 OAuth", "打开系统浏览器", "等待浏览器", "交换授权码", "保存授权凭据"} {
		if !strings.Contains(trace, stage) {
			t.Fatalf("missing progress stage %q: %s", stage, trace)
		}
	}
	if strings.Index(trace, "等待浏览器") < strings.Index(trace, "打开系统浏览器") || strings.Contains(trace, origin) || strings.Contains(trace, "one-use-code") {
		t.Fatal("incorrect or unsafe progress")
	}
	get := func(want string) {
		got, e := readContestKey(t.Context(), c.Root, "demo", endpoint)
		if e != nil || got != want {
			t.Errorf("unexpected contest key or error %v", e)
		}
	}
	get("access-before")
	if raw, err := ReadCredential(c.Root, contestKeyID("demo"), "contest|"+endpoint); err == nil || raw != "" {
		t.Fatal("manual token reader received a refresh grant")
	}
	if value, e := readContestKey(t.Context(), c.Root, "demo", endpoint+"/other"); e == nil || value != "" {
		t.Fatal("credential escaped binding")
	}
	expire := func() {
		raw, e := storedContestKey(c.Root, "demo", endpoint)
		if e != nil {
			t.Fatal(e)
		}
		b, e := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(raw, contestOAuthPrefix))
		var grant contestGrant
		if e != nil || json.Unmarshal(b, &grant) != nil {
			t.Fatal("bad persisted grant")
		}
		grant.Token.Expiry = time.Now().Add(-time.Hour)
		if e = grant.save(c.Root, "demo", endpoint, raw); e != nil {
			t.Fatal(e)
		}
	}
	expire()
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() { get("access-after") })
	}
	wg.Wait()
	if refreshCalls.Load() != 1 {
		t.Fatal("multiple rotations")
	}
	revoked.Store(true)
	expire()
	if v, e := readContestKey(t.Context(), c.Root, "demo", endpoint); v != "" || !errors.Is(e, errContestReauthorize) || strings.Contains(e.Error(), "private-detail") {
		t.Fatal("stale grant or unsafe refresh error")
	}
	if err = SaveCredential(c.Root, contestKeyID("demo"), "contest|"+endpoint, "manual-token"); err != nil {
		t.Fatal(err)
	}
	get("manual-token")
	if err = DeleteCredential(c.Root, contestKeyID("demo")); err != nil {
		t.Fatal(err)
	}
	get("")
	// A browser round trip can outlive the profile it started from.
	err = c.AuthorizeContest(t.Context(), "demo", func(target string) error {
		_, e := Update(c, "mcp", func(next *Config) error {
			next.Servers["demo"] = contest.Config{URL: endpoint + "/changed"}
			return nil
		})
		if e != nil {
			t.Fatal(e)
		}
		return present(target)
	})
	if err == nil {
		t.Fatal("saved a credential after the endpoint changed")
	}
	get("")
}

func TestContestOAuthIssuerPathAndStaleChallenge(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		origin := "http://" + r.Host
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/tenant/mcp":
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+origin+`/stale"`)
			w.WriteHeader(http.StatusUnauthorized)
		case "/stale", "/.well-known/oauth-authorization-server/tenant", "/.well-known/openid-configuration/tenant":
			w.WriteHeader(http.StatusNotFound)
		case "/.well-known/oauth-protected-resource/tenant/mcp":
			fmt.Fprintf(w, `{"resource":"%s/tenant/mcp","authorization_servers":["%s/tenant"]}`, origin, origin)
		case "/tenant/.well-known/openid-configuration":
			fmt.Fprintf(w, `{"issuer":"%s/tenant","authorization_endpoint":"%s/auth","token_endpoint":"%s/token","code_challenge_methods_supported":["S256"]}`, origin, origin, origin)
		default:
			t.Error("unexpected discovery path")
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	cfg, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Servers["demo"] = contest.Config{URL: srv.URL + "/tenant/mcp"}
	err = cfg.AuthorizeContest(t.Context(), "demo", func(string) error { return errors.New("unexpected launch") })
	if err == nil || !strings.Contains(err.Error(), "动态客户端注册") || requests.Load() != 6 {
		t.Fatalf("bad fallback: %d calls, %v", requests.Load(), err)
	}
}

func TestContestOAuthCancellationStages(t *testing.T) {
	for _, stall := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		blocked := make(chan struct{})
		var waiting bool
		_, err = contestCallback(ctx, listener, func(string) error {
			if stall {
				cancel()
				<-blocked
			}
			return nil
		}, "private-target", "fixture", &oauthex.AuthServerMeta{}, func(stage string) {
			if strings.Contains(stage, "等待浏览器") {
				waiting = true
				cancel()
			}
		})
		close(blocked)
		cancel()
		listener.Close()
		if !errors.Is(err, context.Canceled) || waiting == stall {
			t.Fatalf("stall=%t waiting=%t err=%v", stall, waiting, err)
		}
	}
}

func TestContestOAuthSlowEndpointTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()
	cfg, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Servers["demo"] = contest.Config{URL: srv.URL + "/mcp"}
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	err = cfg.AuthorizeContest(ctx, "demo", func(string) error { return errors.New("unexpected launch") })
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "检查 MCP") || strings.Contains(err.Error(), srv.URL) {
		t.Fatalf("missing safe timeout: %v", err)
	}
}

func TestContestOAuthSlowStreamDoesNotBlockDiscovery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mcp":
			// An MCP GET may open a stream and not produce any headers yet.
			select {
			case <-r.Context().Done():
			case <-time.After(6 * time.Second):
				t.Error("MCP stream probe was not cancelled")
			}
		case "/.well-known/oauth-protected-resource/mcp":
			http.NotFound(w, r)
		case "/.well-known/oauth-protected-resource":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"resource":"http://%s","authorization_servers":["http://%s/login"]}`, r.Host, r.Host)
		default:
			t.Error("unexpected request")
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	resource, issuer, _, err := discoverContest(ctx, contestHTTP(true), srv.URL+"/mcp", true, func(string) {})
	if err != nil || resource != srv.URL || issuer != srv.URL+"/login" {
		t.Fatalf("discovery did not recover after stream timeout: %v", err)
	}
}

func TestContestOAuthFailureIsolation(t *testing.T) {
	for _, s := range []string{"https://127.0.0.1/token", "https://[::1]/login", "https://169.254.169.254/", "https://192.168.1.2/register", "https://100.64.0.1/token", "https://host.invalid/token?secret=value"} {
		if contestOAuthURL(s, false) {
			t.Fatal("accepted private or credential-bearing authorization destination")
		}
	}
	var visits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		visits.Add(1)
		switch r.URL.Path {
		case "/mcp":
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="http://`+r.Host+`/resource"`)
			w.WriteHeader(401)
		case "/resource":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"resource":"http://wrong/resource","authorization_servers":["http://wrong.example"]}`)
		default:
			t.Error("request outside expected path")
		}
	}))
	defer srv.Close()
	c, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c.Servers["demo"] = contest.Config{URL: srv.URL + "/mcp"}
	fail := func(string) error { t.Fatal("unexpected browser"); return nil }
	if err = c.AuthorizeContest(t.Context(), "demo", fail); err == nil || visits.Load() != 2 {
		t.Fatal("accepted mismatched resource metadata")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if e := c.AuthorizeContest(ctx, "demo", fail); !errors.Is(e, context.Canceled) || visits.Load() != 2 {
		t.Fatal("ignored cancellation")
	}
	for _, endpoint := range []string{"http://example.invalid/mcp", "https://user:pass@example.invalid/mcp", "https://example.invalid/mcp?token=private", "file:///foo"} {
		c.Servers["demo"] = contest.Config{URL: endpoint}
		if e := c.AuthorizeContest(t.Context(), "demo", fail); e == nil || strings.Contains(e.Error(), "private") {
			t.Fatal("unsafe endpoint")
		}
	}
}
