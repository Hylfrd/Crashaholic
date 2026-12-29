package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func TestWebFetchProjectSnapshot(t *testing.T) {
	// The test proxy terminates CONNECT locally. No DNS or outbound access.
	var hits atomic.Int32
	body := "A" + strings.Repeat("文档🙂\n", 5000) + "    end"
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "CONNECT" || r.Host != "8.8.8.8:80" {
			t.Errorf("unexpected destination %s", r.Host)
			w.WriteHeader(403)
			return
		}
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		fmt.Fprint(conn, "HTTP/1.1 200 Connection Established\r\n\r\n")
		get, err := http.ReadRequest(rw.Reader)
		if err != nil || get.RequestURI != "/doc" {
			t.Errorf("unexpected request: %v %v", get, err)
			return
		}
		n := hits.Add(1)
		fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Type: text/html; charset=utf-8\r\nConnection: close\r\n\r\n<title>doc %d</title><main><pre>%s</pre></main>", n, body)
	}))
	defer proxy.Close()
	cfg, err := settings.Load(t.TempDir())
	checkTest(t, err)
	cfg, err = settings.Update(cfg, "settings", func(c *settings.Config) error { c.Limits.Proxy = proxy.URL; return nil })
	checkTest(t, err)
	cfg, err = settings.Update(cfg, "search", func(c *settings.Config) error {
		c.Search.TextEnabled = false
		c.Search.ImageEnabled = false
		return nil
	})
	checkTest(t, err)
	p, err := project.Create(cfg.Root, "fetch", "manual")
	checkTest(t, err)
	defer p.Close()
	var current agent.LocalTurn
	r, err := OpenPaused(t.Context(), p, cfg, func(_ context.Context, _ agent.Config, turn agent.LocalTurn) (string, error) {
		current = turn
		return "", nil
	})
	checkTest(t, err)
	defer r.Close()
	tools := func(role string) map[string]tool.CoreTool {
		s := project.Session{ID: role, Role: role}
		_, err := r.runTurn(t.Context(), agent.Config{}, agent.LocalTurn{Role: role, Tools: r.tools(s)}, s, "user:fetch", "")
		checkTest(t, err)
		m := map[string]tool.CoreTool{}
		for _, v := range current.Tools {
			m[v.Name()] = v
		}
		return m
	}
	off, err := r.Options()
	checkTest(t, err)
	for _, role := range []string{"main", "triage", "command", "solver", "writeup"} {
		m := tools(role)
		if m["web_fetch"] == nil || m["read_web_fetch"] == nil || m["web_search"] != nil || m["image_search"] != nil || !strings.Contains(current.Prompt, "web_fetch(url)") {
			t.Fatal("direct URL reading must not depend on project search", role)
		}
	}
	raw := json.RawMessage(`{"url":"http://8.8.8.8/doc#part","format":"text"}`)
	type page struct {
		Ref     string `json:"fetch_ref"`
		Content string
		Title   string
		Next    int  `json:"next_byte_offset"`
		Hit     bool `json:"cache_hit"`
	}
	fetch := func(f tool.CoreTool, in json.RawMessage) page {
		t.Helper()
		result, err := f.Call(t.Context(), in, nil)
		checkTest(t, err)
		if result.IsError {
			t.Fatal(result.Flatten())
		}
		var got page
		checkTest(t, json.Unmarshal([]byte(result.Flatten()), &got))
		return got
	}
	first := fetch(tools("main")["web_fetch"], raw)
	on := off
	on.WebSearch = true
	checkTest(t, r.SaveOptions(off, on))
	for _, role := range []string{"main", "triage", "command", "solver", "writeup"} {
		m := tools(role)
		if m["web_fetch"] == nil || m["read_web_fetch"] == nil || m["web_search"] != nil || m["image_search"] != nil || !strings.Contains(current.Prompt, "web_fetch(url)") {
			t.Fatal("bad tool set", role)
		}
	}
	other := tools("solver")
	second := fetch(other["web_fetch"], raw)
	if first.Hit || !second.Hit || second.Ref != first.Ref || first.Ref == "" || first.Next != len(first.Content) || first.Next == 0 || hits.Load() != 1 {
		t.Fatal("invalid shared cache or initial offset")
	}
	fresh := fetch(other["web_fetch"], json.RawMessage(`{"url":"http://8.8.8.8/doc","format":"text","cache":"refresh"}`))
	if fresh.Title != "doc 2" || fresh.Ref == first.Ref || fresh.Hit {
		t.Fatal("refresh did not create a distinct snapshot")
	}
	text := first.Content
	var input json.RawMessage
	for pos := first.Next; pos != 0; {
		input, _ = json.Marshal(map[string]any{"fetch_ref": first.Ref, "byte_offset": pos})
		out, err := other["read_web_fetch"].Call(t.Context(), input, nil)
		checkTest(t, err)
		if out.IsError || len(out.Content) != 2 {
			t.Fatal(out.Flatten())
		}
		var meta page
		checkTest(t, json.Unmarshal([]byte(out.Content[0].Text), &meta))
		text += out.Content[1].Text
		if meta.Next != 0 && (meta.Next <= pos || meta.Next != len(text)) {
			t.Fatal("bad byte offset")
		}
		pos = meta.Next
	}
	if text != body || hits.Load() != 2 {
		t.Fatalf("snapshot lost data or refetched: got %d bytes, hits %d", len(text), hits.Load())
	}
	checkTest(t, r.SaveOptions(on, off))
	for name, in := range map[string]json.RawMessage{"web_fetch": raw, "read_web_fetch": input} {
		out, err := other[name].Call(t.Context(), in, nil)
		if err != nil || out.IsError {
			t.Errorf("%s depended on search switch: %v", name, err)
		}
	}
}
