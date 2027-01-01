package service

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/manual"
	"github.com/Hylfrd/Crashaholic/internal/project"
	rt "github.com/Hylfrd/Crashaholic/internal/runtime"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func TestHistoryIncludesToolsReceiptsAndInterruptedCalls(t *testing.T) {
	root := t.TempDir()
	cfg, err := settings.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Providers["fixture"] = settings.Provider{Protocol: "openai", BaseURL: "http://localhost/v1"}
	cfg.Models["default"] = settings.Model{ProviderID: "fixture", Name: "fixture"}
	db, err := project.Create(root, "fixture", "manual")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	started := make(chan struct{})
	r, err := rt.OpenPaused(t.Context(), db, cfg, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		v.Emit("visible_delta", "公开回复")
		for _, e := range []agent.ToolActivity{
			{CallID: "private-key-A", Name: "read_file", Status: "running", Instruction: `{"path":"test.md","limit":50}`},
			{CallID: "private-key-B", Name: "read_file", Status: "running", Instruction: "other.txt"},
			{CallID: "private-key-B", Name: "read_file", Status: "failed", Result: "permission denied: other.txt"},
			{CallID: "private-key-A", Name: "read_file", Status: "completed", Result: "完整工具返回 A"},
			{CallID: "private-key-C", Name: "bash", Status: "running", Instruction: "ls"},
		} {
			v.OnTool(e)
		}
		v.Emit("thinking", "sensitive internal notes")
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	runtime := manual.Wrap(r)
	defer r.Close()
	turn, err := r.SendFiles("main", "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("no simulated tool activity")
	}
	if err = db.Emit("progress", "topic", db.Info.MainID, "已登记"); err != nil {
		t.Fatal(err)
	}
	if live := preview(runtime, "main"); !strings.Contains(live.Text, "公开回复") || live.ActivityVersion != 5 || live.Detail != "bash" {
		t.Fatal(live)
	}
	verify := func(r *rt.Engine, last string) {
		t.Helper()
		entries, e := history(manual.Wrap(r), "main")
		if e != nil {
			t.Fatal(e)
		}
		tools := []HistoryEntry{}
		receipts := 0
		for _, v := range entries {
			if text := fmt.Sprint(v); strings.Contains(text, "private-key") || strings.Contains(text, "sensitive") {
				t.Fatal("private data in shared timeline")
			}
			switch v.Position {
			case 4:
				if v.ID != turn || v.ActivityID == 0 || v.StartedMS == 0 || v.Detail != "running" && v.EndedMS < v.StartedMS {
					t.Fatal(v)
				}
				tools = append(tools, v)
			case 5:
				if v.Detail != "topic" || v.Text != "已登记" {
					t.Fatal(v)
				}
				receipts++
			}
		}
		if receipts != 1 || len(tools) != 3 || tools[0].Detail != "completed" || tools[1].Detail != "failed" || tools[2].Detail != last {
			t.Fatalf("incorrect timeline: %+v", entries)
		}
		if tools[1].Instruction != "other.txt" || tools[1].Result != "permission denied: other.txt" || tools[2].Instruction != "ls" {
			t.Fatalf("activities mixed or missing: %+v", tools)
		}
		if tools[0].Instruction != `{"path":"test.md","limit":50}` || tools[0].Result != "完整工具返回 A" {
			t.Fatalf("private tool details missing: %+v", tools[0])
		}
	}
	verify(r, "running")
	r.Close()
	reopened, e := rt.OpenPaused(t.Context(), db, cfg, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer reopened.Close()
	verify(reopened, "interrupted")
	var n int
	if err = db.DB.QueryRow("SELECT count(*) FROM turns").Scan(&n); err != nil || n != 1 {
		t.Fatal("progress queued a model turn", n, err)
	}
}
