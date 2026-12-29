package settings

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/contest"
	"golang.org/x/oauth2"
)

// Share the existing private credential slot so an explicit replacement or
// deletion cannot expose an older fallback credential. Base64 is a format
// marker, not encryption. SaveCredential enforces the URL and file policy.
const contestOAuthPrefix = "oauth-v1:"

var errContestReauthorize = errors.New("比赛 OAuth 已失效，请重新授权或手动设置 Token")

type contestGrant struct {
	ClientID string       `json:"client_id"`
	TokenURL string       `json:"token_url"`
	Token    oauth2.Token `json:"token"`
}

// Serialize refresh-token rotation per private file; never hold this lock
// while waiting for a browser callback.
var contestGrantLocks sync.Map

func grantLock(root, id string) *sync.Mutex {
	l, _ := contestGrantLocks.LoadOrStore([2]string{root, id}, new(sync.Mutex))
	return l.(*sync.Mutex)
}

func contestOAuthURL(addr string, local bool) bool {
	u, err := url.Parse(addr)
	if err != nil || !ValidContestEndpoint(addr) {
		return false
	}
	if ip, e := netip.ParseAddr(u.Hostname()); e == nil {
		return oauthAddress(ip, local)
	}
	return local || !strings.EqualFold(strings.TrimSuffix(u.Hostname(), "."), "localhost")
}

func oauthAddress(ip netip.Addr, local bool) bool {
	ip = ip.Unmap()
	if ip.IsLoopback() {
		return local
	}
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !netip.MustParsePrefix("100.64.0.0/10").Contains(ip)
}

// All public requests (discovery, registration, exchange and refresh) use
// the same guarded proxy routing. Local test/development MCP endpoints
// remain loopback-only and never send a callback through a proxy.
func contestHTTP(local bool) *http.Client {
	c := &http.Client{Transport: contest.PublicTransport(), Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if !local {
		return c
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: func(_, addr string, _ syscall.RawConn) error {
		host, _, _ := net.SplitHostPort(addr)
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.IsLoopback() {
			return errors.New("OAuth 地址不可用")
		}
		return nil
	}}
	c.Transport = contestOAuthTransport{public: c.Transport, loopback: &http.Transport{DialContext: dialer.DialContext, DisableKeepAlives: true}}
	return c
}

type contestOAuthTransport struct{ public, loopback http.RoundTripper }

func (tr contestOAuthTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	host := req.URL.Hostname()
	if strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback() {
		return tr.loopback.RoundTrip(req)
	}
	return tr.public.RoundTrip(req)
}

func checkContestBinding(root, id, endpoint string) error {
	cfg, err := Load(root)
	if err != nil || cfg.Servers[id].URL != endpoint || cfg.Servers[id].Command != "" {
		return errors.New("比赛 MCP 地址已变更，请重新加载")
	}
	return nil
}

func (g *contestGrant) valid(endpoint string) bool {
	return g.ClientID != "" && contestOAuthURL(g.TokenURL, strings.HasPrefix(endpoint, "http://")) &&
		g.Token.Type() == "Bearer" && validAPIKey(g.Token.AccessToken) && !strings.Contains(g.Token.AccessToken, " ")
}

func (g *contestGrant) save(root, id, endpoint, expected string) error {
	if !g.valid(endpoint) {
		return errContestReauthorize
	}
	if err := checkContestBinding(root, id, endpoint); err != nil {
		return err
	}
	previous, err := storedContestKey(root, id, endpoint)
	if err != nil || previous != expected {
		return errors.New("比赛凭据已更改，请重新加载")
	}
	data, err := json.Marshal(g)
	if err != nil {
		return errContestReauthorize
	}
	return SaveCredential(root, contestKeyID(id), "contest-oauth|"+endpoint, contestOAuthPrefix+base64.RawURLEncoding.EncodeToString(data))
}

// Keep refresh grants out of the manual credential namespace. Older
// clients must fail the binding check rather than send an encoded grant.
func storedContestKey(root, id, endpoint string) (string, error) {
	raw, err := ReadCredential(root, contestKeyID(id), "contest|"+endpoint)
	if err == nil {
		return raw, nil
	}
	grant, e := ReadCredential(root, contestKeyID(id), "contest-oauth|"+endpoint)
	if e != nil || !strings.HasPrefix(grant, contestOAuthPrefix) {
		return "", err
	}
	return grant, nil
}

func readContestKey(ctx context.Context, root, id, endpoint string) (string, error) {
	lock := grantLock(root, id)
	lock.Lock()
	defer lock.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	raw, err := storedContestKey(root, id, endpoint)
	if err != nil {
		return "", errors.New("比赛 Token 与地址不匹配或无法读取，请重新设置")
	}
	encoded, ok := strings.CutPrefix(raw, contestOAuthPrefix)
	if !ok {
		return raw, nil
	}
	var g contestGrant
	data, e := base64.RawURLEncoding.DecodeString(encoded)
	if e != nil || json.Unmarshal(data, &g) != nil || !g.valid(endpoint) {
		return "", errContestReauthorize
	}
	if g.Token.Valid() {
		return g.Token.AccessToken, nil
	}
	if g.Token.RefreshToken == "" {
		return "", errContestReauthorize
	}
	cfg := oauth2.Config{ClientID: g.ClientID, Endpoint: oauth2.Endpoint{TokenURL: g.TokenURL, AuthStyle: oauth2.AuthStyleInParams}}
	if err = checkContestBinding(root, id, endpoint); err != nil {
		return "", err
	}
	refreshed, e := cfg.TokenSource(context.WithValue(ctx, oauth2.HTTPClient, contestHTTP(strings.HasPrefix(endpoint, "http://"))), &g.Token).Token()
	if err = ctx.Err(); err != nil {
		return "", err
	}
	if e != nil {
		var r *oauth2.RetrieveError
		if errors.As(e, &r) && (r.ErrorCode == "invalid_grant" || r.ErrorCode == "invalid_client") {
			return "", errContestReauthorize
		}
		return "", errors.New("比赛 OAuth 刷新失败，原凭据已保留，请稍后重试")
	}
	g.Token = *refreshed
	if !g.Token.Valid() {
		return "", errContestReauthorize
	}
	if err = g.save(root, id, endpoint, raw); err != nil {
		return "", err
	}
	return g.Token.AccessToken, nil
}
