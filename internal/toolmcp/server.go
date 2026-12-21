// Package toolmcp imports explicitly selected external tools for one agent turn.
// Contest endpoints, platform credentials, and contest actions are never imported.
package toolmcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/artex/internal/hostexec"
	"github.com/Autumn-27/norma/tool"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type Server struct {
	Name         string            `toml:"name"`
	Command      string            `toml:"command,omitempty"`
	Args         []string          `toml:"args,omitempty"`
	URL          string            `toml:"url,omitempty"`
	TokenEnv     string            `toml:"token_env,omitempty"`
	Allow        []string          `toml:"allow"`
	Roles        []string          `toml:"roles,omitempty"` // legacy manifests only
	Guide        string            `toml:"guide,omitempty"`
	MethodGuides map[string]string `toml:"method_guides,omitempty"`
	Exposure     string            `toml:"exposure,omitempty"`
}

var (
	serverID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,40}$`)
	methodID = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,128}$`)
	envID    = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
)

func (s Server) Validate() error {
	if !serverID.MatchString(s.Name) || strings.Contains(s.Name, "__") {
		return errors.New("invalid tool MCP server name")
	}
	if (s.Command == "") == (s.URL == "") {
		return errors.New("specify one tool MCP command or URL")
	}
	if s.URL != "" {
		u, err := url.Parse(s.URL)
		if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") || len(s.Args) != 0 {
			return errors.New("invalid tool MCP endpoint or unexpected command arguments")
		}
	} else if strings.TrimSpace(s.Command) == "" || strings.ContainsRune(s.Command, 0) || slices.ContainsFunc(s.Args, func(arg string) bool { return strings.ContainsRune(arg, 0) }) {
		return errors.New("invalid tool MCP command or arguments")
	}
	if s.TokenEnv != "" && !envID.MatchString(s.TokenEnv) {
		return errors.New("invalid tool MCP credential environment variable")
	}
	if s.Exposure != "" && s.Exposure != "direct" && s.Exposure != "deferred" {
		return errors.New("MCP exposure must be direct or deferred")
	}
	if len(s.Allow) == 0 {
		return errors.New("tool MCP requires allowed methods")
	}
	for name, path := range s.MethodGuides {
		if !slices.Contains(s.Allow, name) || path == "" {
			return errors.New("invalid tool MCP method guide")
		}
	}
	seen := map[string]bool{}
	for _, name := range s.Allow {
		if !methodID.MatchString(name) || seen[name] {
			return errors.New("invalid or duplicate tool MCP method")
		}
		seen[name] = true
	}
	return nil
}

const maxFrame = 4 << 20

type httpTransport struct{ token string }

func (t httpTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	if t.token != "" {
		r.Header.Set("Authorization", "Bearer "+t.token)
	}
	resp, err := http.DefaultTransport.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	resp.Body = http.MaxBytesReader(nil, resp.Body, maxFrame)
	return resp, nil
}

func (s Server) transport(ctx context.Context, workDir, token string) (mcp.Transport, error) {
	if s.URL != "" {
		return &mcp.StreamableClientTransport{
			Endpoint: s.URL, DisableStandaloneSSE: true, MaxRetries: -1, MaxEventSize: maxFrame,
			HTTPClient: &http.Client{
				Transport: httpTransport{token}, Timeout: 2 * time.Minute,
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			},
		}, nil
	}
	cmd, err := hostexec.Command(ctx, workDir, s.Command, s.Args...)
	if err != nil {
		return nil, errors.New("tool MCP workspace or command unavailable")
	}
	if token != "" {
		cmd.Env = append(cmd.Env, s.TokenEnv+"="+token)
	}
	return &mcp.CommandTransport{Command: cmd, TerminateDuration: time.Second, MaxLineLength: maxFrame}, nil
}

// Open binds an enabled server to the current turn. Keep ctx
// alive until the turn ends. Always call the returned cleanup on success.
func Open(ctx context.Context, s Server, workDir string) ([]tool.CoreTool, func(), error) {
	if err := s.Validate(); err != nil {
		return nil, nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	token := ""
	if s.TokenEnv != "" {
		token = os.Getenv(s.TokenEnv)
		if token == "" {
			return nil, nil, errors.New("missing tool MCP credential")
		}
	}
	life, cancel := context.WithCancel(ctx)
	transport, err := s.transport(life, workDir, token)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "ctfagent", Version: "1"}, &mcp.ClientOptions{
		Capabilities: &mcp.ClientCapabilities{}, Logger: slog.New(slog.DiscardHandler),
	})
	discover, stop := context.WithTimeout(life, 20*time.Second)
	defer stop()
	// Use initialize rather than the newer protocol's implicit call retry
	// for changed parameter headers. A disconnected call may have taken effect.
	const version = "2025-11-25"
	session, err := client.Connect(discover, transport, &mcp.ClientSessionOptions{ProtocolVersion: version})
	if err != nil {
		cancel()
		return nil, nil, errors.New("tool MCP connection or initialization failed")
	}
	closeSession := sync.OnceFunc(func() { cancel(); _ = session.Close() })
	if session.InitializeResult().ProtocolVersion > version {
		closeSession()
		return nil, nil, errors.New("unsupported tool MCP protocol version")
	}
	tools, err := s.discover(discover, session, token)
	if err != nil {
		closeSession()
		return nil, nil, err
	}
	return tools, closeSession, nil
}

func (s Server) discover(ctx context.Context, session *mcp.ClientSession, token string) ([]tool.CoreTool, error) {
	var cursor string
	var methods = make(map[string]tool.CoreTool)
	var aliases = make(map[string]bool)
	// Bound malformed pagination even if the server keeps changing its cursor.
	for pages := 0; ; pages++ {
		if pages >= 64 {
			return nil, errors.New("tool MCP catalog exceeds page limit")
		}
		page, err := session.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
		if err != nil {
			return nil, errors.New("tool MCP catalog unavailable")
		}
		for _, def := range page.Tools {
			if def == nil || !slices.Contains(s.Allow, def.Name) {
				continue
			}
			entry, err := adapt(session, s.Name, def, token)
			if err != nil {
				return nil, fmt.Errorf("tool MCP %s: %w", def.Name, err)
			}
			if aliases[entry.Name()] {
				return nil, errors.New("duplicate tool MCP method or alias")
			}
			aliases[entry.Name()] = true
			methods[def.Name] = entry
		}
		if page.NextCursor == "" {
			break
		}
		if cursor == page.NextCursor {
			return nil, errors.New("tool MCP repeated a catalog cursor")
		}
		cursor = page.NextCursor
	}
	out := make([]tool.CoreTool, 0, len(s.Allow))
	for _, method := range s.Allow {
		t, ok := methods[method]
		if !ok {
			return nil, fmt.Errorf("tool MCP method %s not advertised", method)
		}
		out = append(out, t)
	}
	return out, nil
}
