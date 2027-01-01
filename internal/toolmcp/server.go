// Package toolmcp imports explicitly selected external tools.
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
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/secureenv"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type Server struct {
	Name     string   `toml:"name"`
	Command  string   `toml:"command,omitempty"`
	Args     []string `toml:"args,omitempty"`
	URL      string   `toml:"url,omitempty"`
	TokenEnv string   `toml:"token_env,omitempty"`
	Token    string   `toml:"-" json:"-"`
	Allow    []string `toml:"allow"`
	Exposure string   `toml:"exposure,omitempty"`
}

// CommandRunner starts one local MCP command in the host's fixed runtime
// environment. Nil keeps the direct current-process runner used by unit tests.
type CommandRunner func(context.Context, string, string, ...string) (*exec.Cmd, error)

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
	seen := map[string]bool{}
	for _, name := range s.Allow {
		if !methodID.MatchString(name) || seen[name] {
			return errors.New("invalid or duplicate tool MCP method")
		}
		seen[name] = true
	}
	return nil
}

const (
	// Four saved tool images can each be up to 3 MiB. Base64 adds one third,
	// plus JSON framing, so one MCP message needs slightly more than 16 MiB.
	maxFrame    = 32 << 20
	maxToolArgs = 4 << 20
)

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

func (s Server) transport(ctx context.Context, workDir, token string, runner CommandRunner) (mcp.Transport, error) {
	if s.URL != "" {
		return &mcp.StreamableClientTransport{
			Endpoint: s.URL, DisableStandaloneSSE: true, MaxRetries: -1, MaxEventSize: maxFrame,
			HTTPClient: &http.Client{Transport: httpTransport{token}, Timeout: 2 * time.Minute},
		}, nil
	}
	var cmd *exec.Cmd
	var err error
	if runner != nil {
		cmd, err = runner(ctx, workDir, s.Command, s.Args...)
	} else {
		cmd, err = stdioCommand(ctx, workDir, s.Command, s.Args...)
	}
	if err != nil {
		return nil, errors.New("tool MCP workspace or command unavailable")
	}
	if token != "" {
		cmd.Env = secureenv.WithValue(cmd.Env, s.TokenEnv, token)
	}
	return &mcp.CommandTransport{Command: cmd, TerminateDuration: time.Second, MaxLineLength: maxFrame}, nil
}

// Open binds an enabled server to the current turn.
func Open(ctx context.Context, s Server, workDir string) ([]tool.CoreTool, func(), error) {
	return OpenWithDisconnect(ctx, s, workDir, nil)
}

// OpenWithDisconnect also notifies long-lived callers when the server exits.
// The caller owns ctx for the connection lifetime and must call cleanup.
func OpenWithDisconnect(ctx context.Context, s Server, workDir string, disconnected func()) ([]tool.CoreTool, func(), error) {
	return OpenWithDisconnectRunner(ctx, s, workDir, disconnected, nil)
}

// OpenWithDisconnectRunner is OpenWithDisconnect with an explicit process
// runner so local stdio MCP servers share the shell's fixed environment.
func OpenWithDisconnectRunner(ctx context.Context, s Server, workDir string, disconnected func(), runner CommandRunner) ([]tool.CoreTool, func(), error) {
	if err := s.Validate(); err != nil {
		return nil, nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	token := ""
	token = s.Token
	if token == "" && s.TokenEnv != "" {
		token = os.Getenv(s.TokenEnv)
		if token == "" {
			return nil, nil, errors.New("missing tool MCP credential")
		}
	}
	// Session servers may own children and temporary resources. After
	// discovery, let the SDK close their stdin before it escalates to signals.
	// During startup keep cancellation immediate, even if Connect hangs.
	parent := ctx
	if disconnected != nil {
		parent = context.WithoutCancel(ctx)
	}
	life, cancel := context.WithCancel(parent)
	if disconnected != nil {
		stopAbort := context.AfterFunc(ctx, cancel)
		defer stopAbort()
	}
	transport, err := s.transport(life, workDir, token, runner)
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
	closeSession := sync.OnceFunc(func() { _ = session.Close(); cancel() })
	if session.InitializeResult().ProtocolVersion > version {
		closeSession()
		return nil, nil, errors.New("unsupported tool MCP protocol version")
	}
	tools, err := s.discover(discover, session)
	if err != nil {
		closeSession()
		return nil, nil, err
	}
	if disconnected != nil {
		context.AfterFunc(ctx, closeSession)
		go func() {
			_ = session.Wait()
			disconnected()
		}()
	}
	return tools, closeSession, nil
}

func (s Server) discover(ctx context.Context, session *mcp.ClientSession) ([]tool.CoreTool, error) {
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
			entry, err := adapt(session, s.Name, def)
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
