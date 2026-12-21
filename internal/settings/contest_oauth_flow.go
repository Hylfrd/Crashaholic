package settings

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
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
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	local := strings.HasPrefix(endpoint, "http://")
	client := contestHTTP(local)
	resource, issuer, scopes, err := discoverContest(ctx, client, endpoint, local)
	if err != nil {
		return err
	}
	meta, err := auth.GetAuthServerMetadata(ctx, issuer, client)
	if err != nil || meta == nil || strings.TrimSuffix(meta.Issuer, "/") != strings.TrimSuffix(issuer, "/") {
		return errors.New("无法验证 OAuth 授权服务器信息，请检查服务配置或手动设置 Token")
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
	authURL, _ := url.Parse(meta.AuthorizationEndpoint)
	addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", authURL.Hostname())
	if err != nil || len(addresses) == 0 {
		return errors.New("无法解析 OAuth 浏览器授权地址")
	}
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
	reg, err := oauthex.RegisterClient(ctx, meta.RegistrationEndpoint, &oauthex.ClientRegistrationMetadata{
		ClientName: "ctfagent", ApplicationType: "native", RedirectURIs: []string{redirect}, GrantTypes: grants,
		ResponseTypes: []string{"code"}, TokenEndpointAuthMethod: "none",
	}, client)
	if err != nil || reg.ClientSecret != "" || (reg.TokenEndpointAuthMethod != "" && reg.TokenEndpointAuthMethod != "none") {
		return errors.New("OAuth 公开客户端注册失败，请检查服务是否允许动态注册")
	}
	cfg := oauth2.Config{ClientID: reg.ClientID, RedirectURL: redirect, Scopes: scopes, Endpoint: oauth2.Endpoint{
		AuthURL: meta.AuthorizationEndpoint, TokenURL: meta.TokenEndpoint, AuthStyle: oauth2.AuthStyleInParams,
	}}
	state, verifier := rand.Text(), oauth2.GenerateVerifier()
	audience := oauth2.SetAuthURLParam("resource", resource)
	target := cfg.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier), audience)
	code, err := contestCallback(ctx, listener, present, target, state, meta)
	if err != nil {
		return err
	}
	tok, err := cfg.Exchange(context.WithValue(ctx, oauth2.HTTPClient, client), code, oauth2.VerifierOption(verifier), audience)
	if err != nil || tok == nil || !tok.Valid() {
		return errors.New("OAuth 授权码交换失败或返回了无效的 Token")
	}
	lock := grantLock(c.Root, id)
	lock.Lock()
	defer lock.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	g := contestGrant{ClientID: cfg.ClientID, TokenURL: cfg.Endpoint.TokenURL, Token: *tok}
	return g.save(c.Root, id, endpoint, old)
}

// Prefer a server-supplied challenge and fall back to the resource path
// and origin metadata. Do not guess endpoints or issue a protocol operation.
func discoverContest(ctx context.Context, client *http.Client, endpoint string, local bool) (resource, issuer string, scopes []string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", "", nil, errors.New("MCP 地址无效")
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	var hint string
	if resp, e := client.Do(req); e == nil {
		resp.Body.Close()
		challenges, e := oauthex.ParseWWWAuthenticate(resp.Header.Values("WWW-Authenticate"))
		if e != nil {
			return "", "", nil, errors.New("MCP 返回了无效的授权声明")
		}
		for _, ch := range challenges {
			if strings.EqualFold(ch.Scheme, "Bearer") {
				hint = ch.Params["resource_metadata"]
				scopes = strings.Fields(ch.Params["scope"])
				break
			}
		}
	}
	origin := req.URL.Scheme + "://" + req.URL.Host
	candidates := [][2]string{{origin + "/.well-known/oauth-protected-resource" + req.URL.EscapedPath(), endpoint}, {origin + "/.well-known/oauth-protected-resource", origin}}
	if hint != "" {
		candidates = [][2]string{{hint, endpoint}}
	}
	for _, candidate := range candidates {
		if !contestOAuthURL(candidate[0], local) {
			return "", "", nil, errors.New("无效的 MCP 授权发现地址")
		}
		prm, e := oauthex.GetProtectedResourceMetadata(ctx, candidate[0], candidate[1], client)
		if e != nil {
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

func contestCallback(ctx context.Context, listener net.Listener, present func(string) error, target, state string, meta *oauthex.AuthServerMeta) (string, error) {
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
	if present(target) != nil {
		return "", errors.New("无法打开 OAuth 授权页，请检查浏览器设置")
	}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case result := <-done:
		return result.code, result.err
	}
}
