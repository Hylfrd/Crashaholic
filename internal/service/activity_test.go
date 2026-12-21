package service

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/project"
	rt "github.com/Autumn-27/artex/internal/runtime"
	"github.com/Autumn-27/artex/internal/settings"
)

func TestHistoryIncludesToolsReceiptsAndInterruptedCalls(t *testing.T) {
	root := t.TempDir()
	cfg, err := settings.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Models["default"] = settings.Model{Provider: "openai", Name: "fixture"}
	db, err := project.Create(root, "fixture", "manual")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	started := make(chan struct{})
	r, err := rt.OpenPaused(t.Context(), db, cfg, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		v.Emit("visible_delta", "公开回复")
		for _, e := range []agent.ToolActivity{
			{CallID: "private-key-A", Name: "read_file", Status: "running", Execution: "相对路径：test.md"},
			{CallID: "private-key-B", Name: "read_file", Status: "running", Execution: "相对路径：other.txt"},
			{CallID: "private-key-B", Name: "read_file", Status: "failed", Execution: "失败类型：权限不足"},
			{CallID: "private-key-A", Name: "read_file", Status: "completed", TextBytes: 37, Execution: "下页字节：37"},
			{CallID: "private-key-C", Name: "bash", Status: "running", Execution: "程序：ls"},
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
	if live := preview(r, "main"); !strings.Contains(live.Text, "公开回复") || live.ActivityVersion != 5 || live.Detail != "bash" {
		t.Fatal(live)
	}
	verify := func(r *rt.Runtime, last string) {
		t.Helper()
		entries, e := history(r, "main")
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
		if receipts != 1 || len(tools) != 3 || tools[0].Detail != "completed" || !strings.Contains(tools[0].Text, "37") || tools[1].Detail != "failed" || tools[2].Detail != last {
			t.Fatalf("incorrect timeline: %+v", entries)
		}
		if tools[0].Execution != "相对路径：test.md\n下页字节：37" || tools[1].Execution != "相对路径：other.txt\n失败类型：权限不足" || tools[2].Execution != "程序：ls" {
			t.Fatalf("activities mixed or missing: %+v", tools)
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
	// Simulate a project from before the optional execution table existed.
	reopened.Close()
	if _, err = db.DB.Exec("DROP TABLE tool_execution"); err != nil {
		t.Fatal(err)
	}
	legacy, err := rt.OpenPaused(t.Context(), db, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	rows, err := history(legacy, "main")
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, row := range rows {
		if row.Position == 4 {
			seen++
			if row.Execution != "" || row.Text == "" {
				t.Fatal("bad legacy row", row)
			}
		}
	}
	if seen != 3 {
		t.Fatal("lost legacy activity rows", seen)
	}
}
