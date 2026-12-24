package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/settings"
	"github.com/gdamore/tcell/v2"
)

func TestContestJSONAndMCPSettings(t *testing.T) {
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
	if got := screen(); a.prefs.profile != "sample" || a.prefs.edit != nil || !strings.Contains(got, "匿名") || !strings.Contains(got, "在浏览器中授权") {
		t.Fatalf("anonymous import: %s", got)
	}
	if note := contestSaved(a.cfg, "sample", true); !strings.Contains(note, "匿名") || !strings.Contains(note, "Token") || !strings.Contains(note, "OAuth") {
		t.Fatal("missing authentication choices")
	}
	a.key(tcell.NewEventKey(tcell.KeyRune, 'N', 0))
	paste("manual https://example.invalid/v2")
	enter()
	if a.prefs.profile != "manual" || a.cfg.Servers["manual"].URL != "https://example.invalid/v2" {
		t.Fatal("name URL entry unavailable")
	}
	const doc = `{"mcpServers":{"secure":{"type":"http","url":"https://example.invalid","headers":{"Authorization":"Bearer fixture-only-value"}}}}`
	paste(doc)
	if got := screen(); strings.Contains(got, "fixture-only-value") || !strings.Contains(got, "内容已隐藏") {
		t.Fatal("secret shown")
	}
	enter()
	if saved, e := a.cfg.HasContestToken("secure"); e != nil || !saved || a.prefs.edit != nil || len(a.draft.text) > 0 {
		t.Fatal("credential not stored separately")
	}
	mcp, e := os.ReadFile(filepath.Join(cfg.Root, "config", "mcp.toml"))
	if e != nil || strings.Contains(string(mcp), "fixture-only-value") || strings.Contains(screen(), "fixture-only-value") {
		t.Fatal("credential escaped editor")
	}
	a.settings = false
	a.backend = &backend{client: a.client()}
	a.board = board{Mode: "manual", Topics: []topic{{ID: "main", Sessions: []session{{ID: "main", Role: "main"}}}}}
	a.begin("chat")
	paste(doc)
	if got := screen(); strings.Contains(got, "fixture-only-value") || !strings.Contains(got, "凭据已隐藏") {
		t.Fatal("Main configuration shown")
	}
	// The paste remains a configuration draft even after its key is edited.
	a.draft.replace(0, 15, []rune("changed"))
	a.submit()
	if a.sending != nil || !a.compose.contestConfig || a.form != "chat" || strings.Contains(a.note, "fixture-only-value") {
		t.Fatal("invalid configuration was sent to chat")
	}
}

func TestContestAuthorizationCancellation(t *testing.T) {
	a := app{ctx: t.Context(), settings: true, prefs: preferences{page: 3}}
	ended := make(chan struct{})
	a.startContestAuthorization("sample", func(ctx context.Context, id string, present func(string) error, progress func(string)) error {
		defer close(ended)
		<-ctx.Done()
		return ctx.Err()
	}, nil)
	if a.prefs.auth.events == nil {
		t.Fatal("no cancel action")
	}
	a.key(tcell.NewEventKey(tcell.KeyEscape, 0, 0))
	if a.prefs.auth.events != nil || a.prefs.auth.cancel != nil || !a.settings {
		t.Fatal("cancel left settings or pending work")
	}
	select {
	case <-ended:
	case <-time.After(time.Second):
		t.Fatal("authorization not cancelled")
	}
}

func TestContestBrowserArguments(t *testing.T) {
	const uri = "https://example.invalid/auth?state=abc&redirect_uri=http%3A%2F%2Flocalhost&scope=one%20two"
	for _, wsl := range []bool{false, true} {
		cmd, err := browserCommand(t.Context(), uri, "linux", wsl)
		if err != nil {
			t.Fatal(err)
		}
		if wsl {
			b, e := io.ReadAll(cmd.Stdin)
			if e != nil || string(b) != uri || !strings.HasSuffix(cmd.Args[0], "powershell.exe") || strings.Contains(strings.Join(cmd.Args, " "), "example.invalid") {
				t.Fatal("authorization URL must use stdin, not PowerShell arguments")
			}
		} else if cmd.Args[0] != "xdg-open" || cmd.Args[len(cmd.Args)-1] != uri {
			t.Fatal("authorization URL not passed as an individual Linux browser argument")
		}
	}
	for _, raw := range []string{"file:///tmp/file", "https://user@example.invalid", "http://example.invalid/auth", "https://example.invalid/auth#fragment", "https://example.invalid/\r\n"} {
		if _, err := browserCommand(t.Context(), raw, "linux", true); err == nil {
			t.Fatal("invalid authorization address was accepted")
		}
	}
}

func TestContestAuthorizationFallback(t *testing.T) {
	screen := tcell.NewSimulationScreen("UTF-8")
	if e := screen.Init(); e != nil {
		t.Fatal(e)
	}
	defer screen.Fini()
	screen.SetSize(72, 20)
	a := app{ctx: t.Context(), screen: screen, settings: true, prefs: preferences{page: 3}}
	const target = "https://example.invalid/auth?state=temporary-fixture"
	const wait = "等待浏览器授权回调（最多 3 分钟）"
	advance := make(chan struct{})
	a.startContestAuthorization("sample", func(ctx context.Context, id string, present func(string) error, progress func(string)) error {
		progress("正在验证授权地址")
		if err := present(target); err != nil {
			return err
		}
		progress(wait)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-advance:
		}
		progress("已收到回调，正在交换授权码")
		return fmt.Errorf("OAuth 授权码交换超时：%w", context.DeadlineExceeded)
	}, func(context.Context, string) error { return errors.New("browser launch failed") })
	defer a.prefs.auth.close()
	next := func() {
		t.Helper()
		select {
		case e := <-a.prefs.auth.events:
			a.authorizationUpdate(e)
		case <-time.After(2 * time.Second):
			t.Fatal("missing OAuth progress")
		}
	}
	for a.prefs.auth.stage != wait {
		next()
	}
	a.draw()
	var text strings.Builder
	for y := range a.h {
		for x := 0; x < a.w; {
			r, _, _, w := screen.GetContent(x, y)
			text.WriteRune(r)
			x += max(1, w)
		}
	}
	for _, label := range []string{"等待浏览器", "未能启动", "C 复制授权链接", "Esc 取消"} {
		if !strings.Contains(text.String(), label) || strings.Contains(text.String(), "temporary-fixture") {
			t.Fatal("missing safe fallback action", label)
		}
	}
	got := make(chan string, 1)
	a.prefs.auth.copyLink(func(_ context.Context, s string) error { got <- s; return nil })
	next()
	if <-got != target || !strings.Contains(a.prefs.auth.notice, "已复制") {
		t.Fatal("copy fallback failed")
	}
	close(advance)
	next()
	if a.prefs.auth.link != "" {
		t.Fatal("stale callback link survived authorization")
	}
	next()
	if !strings.Contains(a.note, "授权码交换超时") || a.prefs.auth.events != nil {
		t.Fatal("lost stage-specific error")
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
			t.Fatal(res)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("check timed out")
	}
}
