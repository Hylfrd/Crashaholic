package settings

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"
)

// Only a configured HTTP service may initiate authorization. Browser and
// issuer errors are intentionally not wrapped: they may contain a complete
// callback URL, authorization code, response body, or bearer token.
func (c Config) AuthorizeContest(ctx context.Context, id string, present func(string) error) error {
	return c.AuthorizeContestWithProgress(ctx, id, present, nil)
}

// HTTP discovery and the actual browser interaction have separate budgets:
// a slow discovery endpoint must not consume the entire interactive timeout.
func (c Config) AuthorizeContestWithProgress(ctx context.Context, id string, present func(string) error, progress func(string)) error {
	if progress == nil {
		progress = func(string) {}
	}
	srv, ok := c.Servers[id]
	endpoint := srv.URL
	if !ok || srv.Command != "" || c.Root == "" || present == nil || !contestOAuthURL(endpoint, true) || strings.Contains(endpoint, "?") {
		return errors.New("请先配置无凭据的 HTTPS MCP 地址")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	old, err := storedContestKey(c.Root, id, endpoint)
	if err != nil {
		return errors.New("私有凭据与当前服务不匹配，请先清除旧凭据")
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	local := strings.HasPrefix(endpoint, "http://")
	client := contestHTTP(local)
	progress("正在检查 MCP 授权要求")
	resource, issuer, scopes, err := discoverContest(ctx, client, endpoint, local, progress)
	if err != nil {
		return err
	}
	progress("正在发现 OAuth 授权服务器")
	discovery, stop := context.WithTimeout(ctx, 12*time.Second)
	meta, err := auth.GetAuthServerMetadata(discovery, issuer, client)
	if err != nil || discovery.Err() != nil {
		e := oauthStepError(discovery, "发现授权服务器", err)
		stop()
		return e
	}
	stop()
	if meta == nil {
		return errors.New("未发现 OAuth 或 OpenID 授权元数据，请检查服务地址或改用 Token")
	}
	if strings.TrimSuffix(meta.Issuer, "/") != strings.TrimSuffix(issuer, "/") {
		return errors.New("OAuth 授权服务器与声明的签发方不匹配")
	}
	if !slices.Contains(meta.CodeChallengeMethodsSupported, "S256") {
		return errors.New("授权服务器未声明 PKCE S256 支持")
	}
	if meta.RegistrationEndpoint == "" {
		return errors.New("授权服务器未开放动态客户端注册，请手动设置 Token")
	}
	for _, addr := range []string{meta.AuthorizationEndpoint, meta.TokenEndpoint, meta.RegistrationEndpoint} {
		if !contestOAuthURL(addr, local) {
			return errors.New("授权服务器返回了无效的 OAuth 端点")
		}
	}
	// The system browser does not use contestHTTP's guarded dialer.
	// Check the destination before handing it any authorization parameters.
	progress("正在验证授权地址")
	authURL, _ := url.Parse(meta.AuthorizationEndpoint)
	dns, stop := context.WithTimeout(ctx, 4*time.Second)
	addresses, err := net.DefaultResolver.LookupNetIP(dns, "ip", authURL.Hostname())
	if err != nil || len(addresses) == 0 {
		e := oauthStepError(dns, "解析授权地址", err)
		stop()
		return e
	}
	stop()
	for _, ip := range addresses {
		if !oauthAddress(ip, local) {
			return errors.New("OAuth 授权地址不可用")
		}
	}
	if err := checkContestBinding(c.Root, id, endpoint); err != nil {
		return err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return errors.New("无法监听 OAuth 本机回调")
	}
	defer listener.Close()
	redirect := "http://" + listener.Addr().String() + "/oauth/callback"
	grants := []string{"authorization_code"}
	if len(meta.GrantTypesSupported) == 0 || slices.Contains(meta.GrantTypesSupported, "refresh_token") {
		grants = append(grants, "refresh_token")
	}
	progress("正在注册 OAuth 公开客户端")
	registration, stop := context.WithTimeout(ctx, 10*time.Second)
	reg, err := oauthex.RegisterClient(registration, meta.RegistrationEndpoint, &oauthex.ClientRegistrationMetadata{
		ClientName: "ctfagent", ApplicationType: "native", RedirectURIs: []string{redirect}, GrantTypes: grants,
		ResponseTypes: []string{"code"}, TokenEndpointAuthMethod: "none",
	}, client)
	if err != nil {
		e := oauthStepError(registration, "动态注册公开客户端", err)
		stop()
		return e
	}
	stop()
	if reg.ClientSecret != "" || (reg.TokenEndpointAuthMethod != "" && reg.TokenEndpointAuthMethod != "none") {
		return errors.New("OAuth 公开客户端注册失败，请检查服务是否允许动态注册")
	}
	cfg := oauth2.Config{ClientID: reg.ClientID, RedirectURL: redirect, Scopes: scopes, Endpoint: oauth2.Endpoint{
		AuthURL: meta.AuthorizationEndpoint, TokenURL: meta.TokenEndpoint, AuthStyle: oauth2.AuthStyleInParams,
	}}
	state, verifier := rand.Text(), oauth2.GenerateVerifier()
	audience := oauth2.SetAuthURLParam("resource", resource)
	target := cfg.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier), audience)
	code, err := contestCallback(ctx, listener, present, target, state, meta, progress)
	if err != nil {
		return err
	}
	progress("已收到回调，正在交换授权码")
	exchange, stop := context.WithTimeout(ctx, 10*time.Second)
	tok, err := cfg.Exchange(context.WithValue(exchange, oauth2.HTTPClient, client), code, oauth2.VerifierOption(verifier), audience)
	if err != nil {
		e := oauthStepError(exchange, "授权码交换", err)
		stop()
		return e
	}
	stop()
	if tok == nil || !tok.Valid() {
		return errors.New("授权服务器返回了无效或过期的 Token")
	}
	progress("正在保存授权凭据")
	lock := grantLock(c.Root, id)
	lock.Lock()
	defer lock.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	g := contestGrant{ClientID: cfg.ClientID, TokenURL: cfg.Endpoint.TokenURL, Token: *tok}
	return g.save(c.Root, id, endpoint, old)
}

func oauthStepError(ctx context.Context, stage string, err error) error {
	if errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	var ne net.Error
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		return fmt.Errorf("OAuth %s超时，请检查网络或系统代理：%w", stage, context.DeadlineExceeded)
	}
	var r *oauth2.RetrieveError
	if errors.As(err, &r) && r.Response != nil {
		return fmt.Errorf("OAuth %s失败（HTTP %d），请重新授权", stage, r.Response.StatusCode)
	}
	var de *net.DNSError
	if errors.As(err, &de) {
		return fmt.Errorf("OAuth %s失败：无法解析域名，请检查 DNS", stage)
	}
	return fmt.Errorf("OAuth %s失败，请检查网络、代理和服务授权配置", stage)
}

// Prefer a server-supplied challenge and fall back to the resource path
// and origin metadata. Do not guess endpoints or issue a protocol operation.
func discoverContest(ctx context.Context, client *http.Client, endpoint string, local bool, progress func(string)) (resource, issuer string, scopes []string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", "", nil, errors.New("MCP 地址无效")
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	var hint string
	// GET can be a long-lived event stream. A challenge is optional; if
	// headers stall, continue with the standard resource discovery paths.
	probe, stop := context.WithTimeout(ctx, 3*time.Second)
	resp, e := client.Do(req.WithContext(probe))
	stop()
	if resp != nil {
		resp.Body.Close()
	}
	if ctx.Err() != nil {
		return "", "", nil, oauthStepError(ctx, "检查 MCP 授权要求", ctx.Err())
	}
	if e == nil {
		challenges, e := oauthex.ParseWWWAuthenticate(resp.Header.Values("WWW-Authenticate"))
		if e != nil {
			return "", "", nil, errors.New("MCP 返回了无效的授权声明")
		}
		for _, ch := range challenges {
			if !strings.EqualFold(ch.Scheme, "Bearer") {
				continue
			}
			if hint == "" {
				hint = ch.Params["resource_metadata"]
			}
			if len(scopes) == 0 {
				scopes = strings.Fields(ch.Params["scope"])
			}
		}
	}
	origin := req.URL.Scheme + "://" + req.URL.Host
	root := origin + "/.well-known/oauth-protected-resource"
	candidates := [][2]string{{root + "/" + strings.TrimLeft(req.URL.EscapedPath(), "/"), endpoint}, {root, origin}}
	if hint != "" && hint != candidates[0][0] {
		candidates = append([][2]string{{hint, endpoint}}, candidates...)
	}
	// Keep SDK validation of the exact resource identifier. A stale hint
	// may return 404; a mismatched resource is not a fallback signal.
	metadataClient := *client
	trace := &metadataStatus{RoundTripper: client.Transport}
	metadataClient.Transport = trace
	for i, candidate := range candidates {
		if !contestOAuthURL(candidate[0], local) {
			return "", "", nil, errors.New("无效的 MCP 授权发现地址")
		}
		progress(fmt.Sprintf("正在读取 MCP 资源元数据（%d/%d）", i+1, len(candidates)))
		lookup, cancel := context.WithTimeout(ctx, 5*time.Second)
		trace.status = 0
		prm, e := oauthex.GetProtectedResourceMetadata(lookup, candidate[0], candidate[1], &metadataClient)
		if lookup.Err() != nil {
			reason := oauthStepError(lookup, "读取 MCP 资源元数据", e)
			cancel()
			if ctx.Err() != nil || i == len(candidates)-1 {
				return "", "", nil, reason
			}
			continue
		}
		cancel()
		if e != nil {
			if hint != "" && i == 0 && trace.status != http.StatusNotFound && trace.status != http.StatusGone {
				if trace.status == 0 {
					return "", "", nil, oauthStepError(ctx, "读取 MCP 资源元数据", e)
				}
				if trace.status != http.StatusOK {
					return "", "", nil, fmt.Errorf("MCP 资源元数据请求失败（HTTP %d），请检查授权服务", trace.status)
				}
				if hint != root {
					return "", "", nil, errors.New("无法验证 MCP 授权声明对应的资源地址")
				}
			}
			continue
		}
		if len(prm.AuthorizationServers) == 0 || !contestOAuthURL(prm.AuthorizationServers[0], local) {
			return "", "", nil, errors.New("MCP 没有有效的授权服务器")
		}
		// Supported scopes describe all possibilities, not a requirement.
		// Only forward the explicit Bearer challenge's scope.
		return prm.Resource, prm.AuthorizationServers[0], scopes, nil
	}
	if hint != "" {
		return "", "", nil, errors.New("无法验证 MCP 授权声明对应的资源地址")
	}
	return endpoint, origin, scopes, nil
}

// The SDK intentionally wraps protocol errors. Retain only the HTTP status
// for discovery decisions, never a remote URL or response body.
type metadataStatus struct {
	http.RoundTripper
	status int
}

func (s *metadataStatus) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := s.RoundTripper.RoundTrip(req)
	if resp != nil {
		s.status = resp.StatusCode
	}
	return resp, err
}

func contestCallback(ctx context.Context, listener net.Listener, present func(string) error, target, state string, meta *oauthex.AuthServerMeta, progress func(string)) (string, error) {
	type reply struct {
		code string
		err  error
	}
	done := make(chan reply, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		q, err := url.ParseQuery(r.URL.RawQuery)
		if r.Method != http.MethodGet || r.Host != listener.Addr().String() || r.URL.Path != "/oauth/callback" || err != nil || len(q["state"]) != 1 || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
			http.Error(w, "无效的本地授权请求。", http.StatusBadRequest)
			return
		}
		result := reply{code: q.Get("code")}
		iss := q.Get("iss")
		if q.Has("error") || len(q["code"]) != 1 || result.code == "" || len(q["iss"]) > 1 || ((meta.AuthorizationResponseIssParameterSupported || q.Has("iss")) && iss != meta.Issuer) {
			result = reply{err: errors.New("OAuth 授权未通过或回调信息不匹配")}
		}
		select {
		case done <- result:
			if result.err == nil {
				io.WriteString(w, "已收到授权回调，请返回终端查看结果。")
				return
			}
			http.Error(w, "授权未通过，请返回终端。", http.StatusBadRequest)
		default:
			http.Error(w, "回调已处理。", http.StatusConflict)
		}
	})
	server := &http.Server{Handler: handler, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, MaxHeaderBytes: 16384, ErrorLog: log.New(io.Discard, "", 0)}
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			select {
			case done <- reply{err: errors.New("OAuth 回调服务中断")}:
			default:
			}
		}
	}()
	defer func() {
		stop, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if server.Shutdown(stop) != nil {
			server.Close()
		}
	}()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	progress("正在打开系统浏览器")
	if err := ctx.Err(); err != nil {
		return "", err
	}
	opened := make(chan error, 1)
	go func() { opened <- present(target) }()
	launch := time.NewTimer(10 * time.Second)
	defer launch.Stop()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-launch.C:
		return "", errors.New("浏览器启动超时，请检查 WSL 互操作或默认浏览器")
	case err := <-opened:
		if err != nil {
			return "", errors.New("无法打开 OAuth 授权页，请检查 WSL 互操作或默认浏览器")
		}
	}
	progress("等待浏览器授权回调（最多 3 分钟）")
	wait, stop := context.WithTimeout(ctx, 3*time.Minute)
	defer stop()
	select {
	case <-wait.Done():
		if errors.Is(wait.Err(), context.Canceled) {
			return "", context.Canceled
		}
		return "", fmt.Errorf("OAuth 回调超时，请检查浏览器授权和 WSL 本机端口转发：%w", context.DeadlineExceeded)
	case result := <-done:
		return result.code, result.err
	}
}
