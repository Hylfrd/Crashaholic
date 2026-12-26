package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Autumn-27/artex/internal/project"
	rt "github.com/Autumn-27/artex/internal/runtime"
	"github.com/Autumn-27/artex/internal/settings"
)

func TestPublishedWriteupHistory(t *testing.T) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	root := t.TempDir()
	cfg, err := settings.Load(root)
	check(err)
	p, err := project.Create(root, "reports", "manual")
	check(err)
	c, _, err := p.Import(project.Input{Name: "report fixture", Description: "v1"})
	check(err)
	member, err := p.NewSession(c.ID, "", "solver")
	check(err)
	f, _, err := p.ReportFlag(member.ID, "local-only")
	check(err)
	check(p.SetFlagStatus(f.ID, "DELIVERED", "fixture"))
	w, err := p.NewWriteup(f.ID)
	check(err)
	r, err := rt.OpenPaused(t.Context(), p, cfg, nil)
	check(err)
	defer func() { r.Close(); p.Close() }()
	rows := func(id string) []HistoryEntry {
		t.Helper()
		h, e := history(r, id)
		check(e)
		return h
	}
	count := func(id, text string, want int) {
		t.Helper()
		n := 0
		for _, row := range rows(id) {
			if strings.Contains(row.Text, text) {
				n++
			}
		}
		if n != want {
			t.Fatalf("session %s: got %d copies of %q, expected %d", id, n, text, want)
		}
	}
	path := filepath.Join(c.Dir, "writeup.md")
	check(os.WriteFile(path, []byte("unpublished draft"), 0600))
	count(w.ID, "unpublished draft", 0)
	check(os.Remove(path))
	const report = "# 清单\n\n**已核对** 24 项"
	check(p.PublishWriteup(w.ID, report))
	if h := rows(w.ID); len(h) == 0 || h[0].ActionKind != project.ActionDownloadArtifact || h[0].ActionTargetID == "" {
		t.Fatalf("published writeup missing structured ZIP action: %+v", h)
	}
	_, err = p.DB.Exec("INSERT INTO turns(session_id,message,status,result,queued_ms,finished_ms) VALUES(?,?,'completed',?,1,2),(?,?,'failed',?,3,4)", w.ID, "prepare", "报告已发布。", w.ID, "revise", "修订失败")
	check(err)
	count("main", report, 0)
	count(member.ID, report, 0)
	count(w.ID, report, 1)
	count(w.ID, "报告已发布。", 1)
	if h := rows(w.ID); len(h) < 3 || h[len(h)-1].Text != "修订失败" {
		t.Fatal("report hid the latest attempt")
	}
	r.Close()
	check(p.Close())
	p, err = project.Open(root, "reports")
	check(err)
	r, err = rt.OpenPaused(t.Context(), p, cfg, nil)
	check(err)
	count(w.ID, report, 1)
	_, err = p.DB.Exec("UPDATE turns SET result=? WHERE session_id=? AND status='completed'", report+"\n", w.ID)
	check(err)
	count(w.ID, report, 1)
	revised, err := p.NewWriteup(f.ID)
	check(err)
	count(revised.ID, report, 0)
	check(p.PublishWriteup(revised.ID, "# Final version"))
	count(w.ID, "# Final version", 0)
	count(revised.ID, "# Final version", 1)
	long := strings.Repeat("图", writeupPreviewBytes/3+8)
	check(p.PublishWriteup(revised.ID, long))
	h := rows(revised.ID)
	if len(h) != 2 || h[0].Label != "Writeup · 已发布" || !utf8.ValidString(h[0].Text) || len(h[0].Text) > writeupPreviewBytes || len(h[0].Text) < writeupPreviewBytes-3 || !strings.Contains(h[1].Text, "256 KiB") {
		t.Fatal("large Markdown was not clipped cleanly")
	}
	data, err := os.ReadFile(path)
	check(err)
	if string(data) != long {
		t.Fatal("preview modified the full report")
	}
	_, _, err = p.Import(project.Input{ID: c.ID, Name: c.Name, Description: "v2"})
	check(err)
	// A stale file on disk, even after a version change, must not revive a report.
	check(os.WriteFile(path, []byte("old body"), 0600))
	count(revised.ID, "old body", 0)
	if len(rows(revised.ID)) != 0 {
		t.Fatal("stale report remained in history")
	}
}
