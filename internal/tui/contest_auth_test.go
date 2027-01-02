package tui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/settings"
	"github.com/gdamore/tcell/v2"
)

func TestContestJSONAndMCPSettingsUseEnvironmentVariables(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := tcell.NewSimulationScreen("UTF-8")
	if err = s.Init(); err != nil {
		t.Fatal(err)
	}
	defer s.Fini()
	s.SetSize(72, 20)
	a := &app{ctx: t.Context(), cfg: cfg, settings: true, prefs: preferences{page: 3}, screen: s}
	screen := func() string {
		a.draw()
		var out strings.Builder
		for y := range a.h {
			for x := 0; x < a.w; {
				r, _, _, w := s.GetContent(x, y)
				out.WriteRune(r)
				x += max(w, 1)
			}
			out.WriteByte('\n')
		}
		return out.String()
	}
	enter := func() { a.key(tcell.NewEventKey(tcell.KeyEnter, 0, 0)) }
	paste := func(text string) {
		a.paste(true)
		for _, r := range text {
			if r == '\n' {
				enter()
			} else {
				a.key(tcell.NewEventKey(tcell.KeyRune, r, 0))
			}
		}
		a.paste(false)
	}
	const plain = "{\n\"mcpServers\": {\n\"sample\": {\"url\": \"https://example.invalid/mcp\"}}}"
	paste(plain)
	if got := screen(); !strings.Contains(got, "内容已隐藏") || len(a.cfg.Servers) > 0 {
		t.Fatal("missing masked pre-import confirmation")
	}
	enter()
	if got := screen(); a.prefs.profile != "sample" || a.prefs.edit != nil || !strings.Contains(got, "未检测到环境变量或本地 Token") {
		t.Fatalf("anonymous import: %s", got)
	}
	if note := contestSaved(a.cfg, "sample", true); !strings.Contains(note, "环境变量") {
		t.Fatal("missing environment variable guidance")
	}
	a.key(tcell.NewEventKey(tcell.KeyRune, 'N', 0))
	paste("manual https://example.invalid/v2")
	enter()
	if a.prefs.profile != "manual" || a.cfg.Servers["manual"].URL != "https://example.invalid/v2" {
		t.Fatal("name URL entry unavailable")
	}
	t.Setenv("SECURE_MCP_TOKEN", "fixture-only-value")
	const doc = `{"mcpServers":{"secure":{"type":"http","url":"https://example.invalid","headers":{"Authorization":"Bearer ${SECURE_MCP_TOKEN}"}}}}`
	paste(doc)
	if got := screen(); strings.Contains(got, "fixture-only-value") || !strings.Contains(got, "内容已隐藏") {
		t.Fatal("secret shown")
	}
	enter()
	if saved, e := a.cfg.HasContestToken("secure"); e != nil || !saved || a.prefs.edit != nil || len(a.draft.text) > 0 {
		t.Fatalf("environment credential not resolved: saved=%v err=%v", saved, e)
	}
	mcp, e := os.ReadFile(filepath.Join(cfg.Root, "config", "mcp.toml"))
	if e != nil || strings.Contains(string(mcp), "fixture-only-value") || !strings.Contains(string(mcp), "SECURE_MCP_TOKEN") {
		t.Fatalf("mcp.toml=%s err=%v", mcp, e)
	}
	a.settings = false
	a.backend = &backend{client: a.client()}
	a.board = board{Mode: "manual", Topics: []topic{{ID: "main", Sessions: []session{{ID: "main", Role: "main"}}}}}
	a.begin("chat")
	paste(doc)
	if got := string(a.draft.text); got != doc {
		t.Fatalf("ordinary chat paste was intercepted: %q", got)
	}
}

func TestContestCheckOnlyListsTools(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			ID     int
			Method string
		}
		if json.NewDecoder(r.Body).Decode(&q) != nil {
			t.Error("missing MCP request")
			return
		}
		var result string
		switch q.Method {
		case "initialize":
			result = `{"protocolVersion":"2025-06-18"}`
		case "notifications/initialized":
			w.WriteHeader(202)
			return
		case "tools/list":
			result = `{"tools":[{"name":"read_document","inputSchema":{"type":"object"}}]}`
		default:
			t.Error("unexpected method", q.Method)
			return
		}
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":%s}`, q.ID, result)
	}))
	defer srv.Close()
	cfg, e := settings.Load(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	_, e = cfg.ImportContest(strings.NewReader(fmt.Sprintf(`{"mcpServers":{"demo":{"type":"http","url":%q}}}`, srv.URL)))
	if e != nil {
		t.Fatal(e)
	}
	cfg, e = settings.Load(cfg.Root)
	if e != nil {
		t.Fatal(e)
	}
	a := &app{ctx: t.Context(), cfg: cfg}
	a.checkContest(cfg, "demo")
	select {
	case res := <-a.prefs.pending:
		if res.err != nil || !strings.Contains(res.note, "1 个工具") {
			t.Fatalf("err=%v res=%+v", res.err, res)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("check timed out")
	}
}
