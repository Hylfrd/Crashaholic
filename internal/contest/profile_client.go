package contest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/secureenv"
	"github.com/Hylfrd/Crashaholic/internal/toolmcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const maxProfileResponse = 8 << 20

// ProfileConnection supplies only runtime values referenced by a profile.
// Secrets stay in process memory and are never stored in Profile.
type ProfileConnection struct {
	Endpoint string
	Token    string
	Python   string
	Secrets  map[string]string
}

type ProfileClient struct {
	profile Profile
	conn    ProfileConnection
	client  *http.Client
}

type ProfileCallError struct {
	Transport string `json:"transport"`
	Status    int    `json:"status,omitempty"`
	Type      string `json:"type,omitempty"`
	Code      string `json:"code,omitempty"`
	Message   string `json:"message"`
	Data      any    `json:"data,omitempty"`
}

func (e *ProfileCallError) Error() string {
	if e.Code != "" {
		return "platform operation " + e.Code + ": " + e.Message
	}
	if e.Status != 0 {
		return fmt.Sprintf("platform operation failed (HTTP %d): %s", e.Status, e.Message)
	}
	return "platform operation failed: " + e.Message
}

func OpenProfile(profile Profile, conn ProfileConnection) (*ProfileClient, error) {
	profile.Normalize()
	if err := profile.Validate(); err != nil {
		return nil, err
	}
	if profile.Transport == TransportHTTP && conn.Endpoint == "" {
		return nil, errors.New("platform profile requires a base endpoint")
	}
	if profile.Transport == TransportPython && strings.TrimSpace(conn.Python) == "" {
		conn.Python = "python3"
	}
	httpClient := &http.Client{
		Timeout: 45 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("too many platform redirects")
			}
			if len(via) > 0 && !sameOrigin(via[0].URL, req.URL) {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
	return &ProfileClient{
		profile: profile,
		conn:    conn,
		client:  httpClient,
	}, nil
}

func (c *ProfileClient) Profile() Profile { return c.profile }

func (c *ProfileClient) Discover(context.Context) (Discovery, error) {
	out := Discovery{Tools: make([]Tool, 0, len(c.profile.Tools))}
	for _, item := range c.profile.Tools {
		out.Tools = append(out.Tools, item.Tool)
	}
	return out, nil
}

func (c *ProfileClient) ProjectTool(server string, def Tool) (tool.CoreTool, error) {
	item, ok := c.profile.Tool(def.Name)
	if !ok {
		return nil, errors.New("operation is not in the current platform profile")
	}
	schema := &mcp.Tool{Name: item.Name, Description: item.Description, InputSchema: item.InputSchema}
	if item.OutputSchema != nil {
		schema.OutputSchema = item.OutputSchema
	}
	return toolmcp.Adapt("project_"+server, schema, func(ctx context.Context, params *mcp.CallToolParams) (*mcp.CallToolResult, error) {
		args, ok := params.Arguments.(map[string]any)
		if !ok {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: `{"error":"platform arguments must be a JSON object"}`}},
				IsError: true,
			}, nil
		}
		value, err := c.Call(ctx, item.Name, args)
		if err != nil {
			var callErr *ProfileCallError
			payload := map[string]any{"error": err.Error()}
			if errors.As(err, &callErr) {
				payload = map[string]any{"error": callErr}
			}
			text, _ := json.Marshal(payload)
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: string(text)}},
				IsError: true,
			}, nil
		}
		text, marshalErr := json.Marshal(value)
		if marshalErr != nil {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: `{"error":"platform result is not JSON encodable"}`}},
				IsError: true,
			}, nil
		}
		return &mcp.CallToolResult{
			Content:           []mcp.Content{&mcp.TextContent{Text: string(text)}},
			StructuredContent: value,
		}, nil
	})
}

func (c *ProfileClient) Call(ctx context.Context, name string, args map[string]any) (any, error) {
	item, ok := c.profile.Tool(name)
	if !ok {
		return nil, errors.New("platform operation is not in the current profile")
	}
	if args == nil {
		args = map[string]any{}
	}
	if c.profile.Transport == TransportHTTP {
		return c.callHTTP(ctx, item.Call.HTTP, args)
	}
	return c.callPython(ctx, item.Call.Python, args)
}

func (c *ProfileClient) DownloadPublicFile(ctx context.Context, rawURL, target string, progress func(int64, int64)) (PublicDownloadResult, error) {
	if c.profile.Transport != TransportHTTP {
		return PublicDownloadResult{}, errors.New("python platform profile does not expose an HTTP attachment downloader")
	}
	requestURL := rawURL
	headers := http.Header{}
	if parsed, err := url.Parse(rawURL); err == nil {
		if base, baseErr := url.Parse(c.conn.Endpoint); baseErr == nil && sameOrigin(parsed, base) {
			if c.profile.Auth != nil {
				switch c.profile.Auth.In {
				case "header":
					headers.Set(c.profile.Auth.Name, c.profile.Auth.Prefix+c.authValue())
				case "query":
					query := parsed.Query()
					query.Set(c.profile.Auth.Name, c.profile.Auth.Prefix+c.authValue())
					parsed.RawQuery = query.Encode()
					requestURL = parsed.String()
				}
			}
		}
	}
	client := &Client{http: &http.Client{}}
	return client.downloadPublicFileWithHeaders(ctx, requestURL, target, systemNetwork(), progress, headers)
}

func (c *ProfileClient) Close() error {
	c.client.CloseIdleConnections()
	return nil
}

func (c *ProfileClient) callHTTP(ctx context.Context, call *HTTPCall, args map[string]any) (any, error) {
	if call == nil {
		return nil, errors.New("profile operation has no HTTP call")
	}
	renderCtx := map[string]any{"args": args, "connection": map[string]any{"endpoint": c.conn.Endpoint}}
	secrets := map[string]any{}
	for name, value := range c.conn.Secrets {
		secrets[name] = value
	}
	renderCtx["secrets"] = secrets
	path, err := renderPath(call.Path, args)
	if err != nil {
		return nil, err
	}
	endpoint, err := resolveProfileURL(c.conn.Endpoint, path)
	if err != nil {
		return nil, err
	}
	query, err := renderStringMap(call.Query, renderCtx)
	if err != nil {
		return nil, err
	}
	values := endpoint.Query()
	for key, raw := range query {
		values.Set(key, scalarString(raw))
	}
	if c.profile.Auth != nil && c.profile.Auth.In == "query" {
		values.Set(c.profile.Auth.Name, c.profile.Auth.Prefix+c.authValue())
	}
	endpoint.RawQuery = values.Encode()

	var body []byte
	if call.Body != nil {
		value, renderErr := renderTemplate(call.Body, renderCtx)
		if renderErr != nil {
			return nil, renderErr
		}
		body, err = json.Marshal(value)
		if err != nil {
			return nil, errors.New("render platform request body")
		}
	}
	req, err := http.NewRequestWithContext(ctx, call.Method, endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("invalid platform request")
	}
	req.Header.Set("Accept", "application/json")
	if call.Body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	headers, err := renderStringMap(call.Headers, renderCtx)
	if err != nil {
		return nil, err
	}
	for key, value := range headers {
		if strings.ContainsAny(key, "\r\n\x00") || strings.ContainsAny(value, "\r\n\x00") {
			return nil, errors.New("invalid platform request header")
		}
		req.Header.Set(key, value)
	}
	if c.profile.Auth != nil && c.profile.Auth.In == "header" {
		req.Header.Set(c.profile.Auth.Name, c.profile.Auth.Prefix+c.authValue())
	}
	resp, err := c.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("platform transport unavailable; outcome unknown")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxProfileResponse+1))
	if err != nil {
		return nil, errors.New("cannot read bounded platform response")
	}
	if len(raw) > maxProfileResponse {
		return nil, errors.New("platform response exceeds 8 MiB")
	}
	value := any(map[string]any{})
	if len(bytes.TrimSpace(raw)) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(&value); err != nil {
			value = map[string]any{"text": string(raw)}
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		value = c.redactValue(value)
		code, message := platformErrorFields(value)
		if message == "" {
			message = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return nil, &ProfileCallError{Transport: "http", Status: resp.StatusCode, Code: code, Message: message, Data: value}
	}
	return c.redactValue(value), nil
}

var templateArgument = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_.-]*)\}`)

func renderPath(path string, args map[string]any) (string, error) {
	var first error
	out := templateArgument.ReplaceAllStringFunc(path, func(raw string) string {
		name := strings.TrimSuffix(strings.TrimPrefix(raw, "{"), "}")
		value, ok := args[name]
		if !ok || value == nil {
			first = fmt.Errorf("missing path argument %q", name)
			return raw
		}
		text, ok := scalarTextValue(value)
		if !ok {
			first = fmt.Errorf("path argument %q must be scalar", name)
			return raw
		}
		return url.PathEscape(text)
	})
	if first != nil {
		return "", first
	}
	if strings.ContainsAny(out, "\r\n\x00") {
		return "", errors.New("path contains control characters")
	}
	return out, nil
}

func resolveProfileURL(base, path string) (*url.URL, error) {
	root, err := url.Parse(strings.TrimRight(strings.TrimSpace(base), "/") + "/")
	if err != nil || root.Scheme == "" || root.Host == "" {
		return nil, errors.New("platform base endpoint is invalid")
	}
	rel, err := url.Parse(strings.TrimPrefix(path, "/"))
	if err != nil || rel.IsAbs() || rel.Host != "" {
		return nil, errors.New("platform relative path is invalid")
	}
	out := root.ResolveReference(rel)
	if !sameOrigin(root, out) {
		return nil, errors.New("platform path escaped its configured origin")
	}
	return out, nil
}

func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}

func renderStringMap(templates map[string]any, ctx map[string]any) (map[string]string, error) {
	out := map[string]string{}
	for key, raw := range templates {
		value, err := renderTemplate(raw, ctx)
		if err != nil {
			return nil, err
		}
		out[key] = scalarString(value)
	}
	return out, nil
}

func renderTemplate(value any, ctx map[string]any) (any, error) {
	switch v := value.(type) {
	case map[string]any:
		if arg, ok := v["$arg"]; ok && len(v) == 1 {
			name, ok := arg.(string)
			if !ok {
				return nil, errors.New("invalid $arg template")
			}
			args, _ := ctx["args"].(map[string]any)
			result, exists := args[name]
			if !exists {
				return nil, fmt.Errorf("missing platform argument %q", name)
			}
			return result, nil
		}
		if connection, ok := v["$connection"]; ok && len(v) == 1 {
			name, ok := connection.(string)
			if !ok {
				return nil, errors.New("invalid $connection template")
			}
			values, _ := ctx["connection"].(map[string]any)
			result, exists := values[name]
			if !exists {
				return nil, fmt.Errorf("platform profile references unknown connection value %q", name)
			}
			return result, nil
		}
		if secret, ok := v["$secret"]; ok && len(v) == 1 {
			name, ok := secret.(string)
			if !ok {
				return nil, errors.New("invalid $secret template")
			}
			values, _ := ctx["secrets"].(map[string]any)
			result, exists := values[name]
			if !exists {
				return nil, fmt.Errorf("missing platform credential %q", name)
			}
			return result, nil
		}
		out := make(map[string]any, len(v))
		for key, child := range v {
			rendered, err := renderTemplate(child, ctx)
			if err != nil {
				return nil, err
			}
			out[key] = rendered
		}
		return out, nil
	case []any:
		out := make([]any, len(v))
		for i, child := range v {
			rendered, err := renderTemplate(child, ctx)
			if err != nil {
				return nil, err
			}
			out[i] = rendered
		}
		return out, nil
	default:
		return value, nil
	}
}

func scalarTextValue(value any) (string, bool) {
	switch v := value.(type) {
	case string:
		return v, true
	case json.Number:
		return v.String(), true
	case float64:
		return fmt.Sprintf("%v", v), true
	case bool:
		return fmt.Sprintf("%t", v), true
	case int:
		return fmt.Sprintf("%d", v), true
	default:
		return "", false
	}
}

func scalarString(value any) string {
	text, ok := scalarTextValue(value)
	if ok {
		return text
	}
	raw, _ := json.Marshal(value)
	return string(raw)
}

func platformErrorFields(value any) (code, message string) {
	object, _ := value.(map[string]any)
	if object == nil {
		return "", ""
	}
	for _, key := range []string{"code", "error_code", "errorCode", "type"} {
		if text, ok := scalarTextValue(object[key]); ok {
			code = text
			break
		}
	}
	for _, key := range []string{"message", "msg", "detail", "error"} {
		switch v := object[key].(type) {
		case string:
			message = v
		case map[string]any:
			if nested, ok := v["message"].(string); ok {
				message = nested
			}
		}
		if message != "" {
			break
		}
	}
	return code, message
}

func (c *ProfileClient) callPython(ctx context.Context, call *PythonCall, args map[string]any) (any, error) {
	if call == nil {
		return nil, errors.New("profile operation has no python call")
	}
	renderCtx := map[string]any{"args": args, "connection": map[string]any{
		"endpoint": c.conn.Endpoint,
		"token":    c.conn.Token,
	}}
	secrets := map[string]any{}
	for name, value := range c.conn.Secrets {
		secrets[name] = value
	}
	renderCtx["secrets"] = secrets
	constructor, err := renderTemplate(c.profile.Constructor, renderCtx)
	if err != nil {
		return nil, err
	}
	constructorPositional, err := renderTemplate(c.profile.ConstructorPositional, renderCtx)
	if err != nil {
		return nil, err
	}
	positional, err := renderTemplate(call.Positional, renderCtx)
	if err != nil {
		return nil, err
	}
	keyword, err := renderTemplate(call.Keyword, renderCtx)
	if err != nil {
		return nil, err
	}
	request, err := json.Marshal(map[string]any{
		"factory": c.profile.Factory, "constructor": constructor,
		"constructor_positional": constructorPositional,
		"method":                 call.Method, "positional": positional, "keyword": keyword,
	})
	if err != nil {
		return nil, err
	}
	callCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(callCtx, c.conn.Python, "-c", profilePythonBridge)
	cmd.Stdin = bytes.NewReader(request)
	cmd.Env = secureenv.Sanitize(os.Environ())
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	if stdout.Len() > maxProfileResponse {
		return nil, errors.New("python platform response exceeds 8 MiB")
	}
	var response struct {
		OK      bool   `json:"ok"`
		Type    string `json:"type"`
		Code    string `json:"code"`
		Message string `json:"message"`
		Data    any    `json:"data"`
	}
	if stdout.Len() > 0 {
		decoder := json.NewDecoder(bytes.NewReader(stdout.Bytes()))
		decoder.UseNumber()
		_ = decoder.Decode(&response)
	}
	if runErr != nil && !response.OK && response.Message == "" {
		if callCtx.Err() != nil {
			return nil, callCtx.Err()
		}
		detail := strings.TrimSpace(stderr.String())
		if len(detail) > 500 {
			detail = detail[:500]
		}
		if detail != "" {
			return nil, &ProfileCallError{Transport: "python", Type: "ProcessError", Message: c.redactText(detail)}
		}
		return nil, &ProfileCallError{Transport: "python", Type: "ProcessError", Message: "python process failed"}
	}
	if !response.OK {
		return nil, &ProfileCallError{Transport: "python", Type: response.Type, Code: response.Code,
			Message: c.redactText(response.Message), Data: c.redactValue(response.Data)}
	}
	return c.redactValue(response.Data), nil
}

func (c *ProfileClient) redactText(text string) string {
	if c.conn.Token != "" {
		text = strings.ReplaceAll(text, c.conn.Token, "[REDACTED]")
	}
	for _, secret := range c.conn.Secrets {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "[REDACTED]")
		}
	}
	return text
}

func (c *ProfileClient) redactValue(value any) any {
	switch v := value.(type) {
	case string:
		return c.redactText(v)
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, child := range v {
			out[key] = c.redactValue(child)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, child := range v {
			out[i] = c.redactValue(child)
		}
		return out
	default:
		return value
	}
}

func (c *ProfileClient) authValue() string {
	if c.profile.Auth != nil && c.profile.Auth.Secret != "" {
		return c.conn.Secrets[c.profile.Auth.Secret]
	}
	return c.conn.Token
}

const profilePythonBridge = `
import importlib
import inspect
import json
import sys

def resolve(name):
    if not name:
        return None
    module_name, sep, attr = name.partition(":")
    value = importlib.import_module(module_name)
    if sep:
        for part in attr.split("."):
            value = getattr(value, part)
    return value

def attr(value, name):
    if not name:
        return value
    for part in name.split("."):
        value = getattr(value, part)
    return value

def clean(value):
    if value is None or isinstance(value, (str, int, float, bool)):
        return value
    if isinstance(value, dict):
        return {str(key): clean(item) for key, item in value.items()}
    if isinstance(value, (list, tuple, set)):
        return [clean(item) for item in value]
    if hasattr(value, "model_dump"):
        return clean(value.model_dump())
    if hasattr(value, "dict"):
        return clean(value.dict())
    if hasattr(value, "__dict__"):
        return clean(vars(value))
    return str(value)

try:
    request = json.load(sys.stdin)
    factory = resolve(request.get("factory", ""))
    if factory is None:
        raise ValueError("python profile requires a module:attribute factory")
    client = factory(*request.get("constructor_positional", []), **request.get("constructor", {}))
    method = request.get("method", "")
    args = request.get("positional", [])
    kwargs = request.get("keyword", {})
    if hasattr(client, "__enter__") and not inspect.isfunction(client) and not inspect.ismethod(client):
        with client as instance:
            callable_target = attr(instance, method)
            result = callable_target(*args, **kwargs)
    else:
        callable_target = attr(client, method)
        result = callable_target(*args, **kwargs)
    print(json.dumps({"ok": True, "data": clean(result)}, ensure_ascii=False))
except Exception as exc:
    print(json.dumps({
        "ok": False,
        "type": type(exc).__name__,
        "code": getattr(exc, "code", "") or "",
        "message": str(exc),
        "data": clean(getattr(exc, "response", None)),
    }, ensure_ascii=False))
`
