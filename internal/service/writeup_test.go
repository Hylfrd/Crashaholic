package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hylfrd/Crashaholic/internal/manual"
	"github.com/Hylfrd/Crashaholic/internal/project"
	rt "github.com/Hylfrd/Crashaholic/internal/runtime"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func TestPublishedWriteupShowsOnlyZipButton(t *testing.T) {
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
	runtime := manual.Wrap(r)
	defer func() { r.Close(); p.Close() }()
	rows := func(id string) []HistoryEntry {
		t.Helper()
		h, e := history(runtime, id)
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
	if len(rows(w.ID)) != 0 {
		t.Fatal("unpublished draft was exposed as a published report")
	}
	check(os.Remove(path))
	const report = "# 清单\n\n**已核对** 24 项"
	check(p.PublishWriteup(w.ID, report))
	h := rows(w.ID)
	if len(h) != 1 || h[0].Label != "⬇ 下载 Writeup（ZIP）" || h[0].Text != "" || h[0].ActionKind != project.ActionDownloadArtifact || h[0].ActionTargetID == "" {
		t.Fatalf("published writeup should expose only the ZIP action: %+v", h)
	}
	count(w.ID, report, 0)
	count("main", report, 0)
	count(member.ID, report, 0)
	_, err = p.DB.Exec("INSERT INTO turns(session_id,message,status,result,queued_ms,finished_ms) VALUES(?,?,'completed',?,1,2),(?,?,'failed',?,3,4)", w.ID, "prepare", "报告已发布。", w.ID, "revise", "修订失败")
	check(err)
	// A completed Writeup reply is the report body itself; the published
	// session shows the ZIP button plus any later failed revision.
	count(w.ID, "报告已发布。", 0)
	count(w.ID, "修订失败", 1)
	h = rows(w.ID)
	buttonAt, failedAt := -1, -1
	for i, row := range h {
		if row.ActionKind == project.ActionDownloadArtifact {
			buttonAt = i
		}
		if row.Position == 1 && row.Text == "修订失败" {
			failedAt = i
		}
	}
	if buttonAt < 0 || failedAt < 0 || buttonAt >= failedAt {
		t.Fatalf("published writeup ordering: %+v", h)
	}
	r.Close()
	check(p.Close())
	p, err = project.Open(root, "reports")
	check(err)
	r, err = rt.OpenPaused(t.Context(), p, cfg, nil)
	check(err)
	runtime = manual.Wrap(r)
	count(w.ID, report, 0)
	_, err = p.DB.Exec("UPDATE turns SET result=? WHERE session_id=? AND status='completed'", report+"\n", w.ID)
	check(err)
	count(w.ID, report, 0)
	revised, err := p.NewWriteup(f.ID)
	check(err)
	count(revised.ID, report, 0)
	check(p.PublishWriteup(revised.ID, "# Final version"))
	count(w.ID, "# Final version", 0)
	count(revised.ID, "# Final version", 0)
	if h := rows(revised.ID); len(h) != 1 || h[0].ActionKind != project.ActionDownloadArtifact {
		t.Fatalf("revised writeup missing ZIP button: %+v", h)
	}
	long := strings.Repeat("图", (256<<10)/3+8)
	check(p.PublishWriteup(revised.ID, long))
	h = rows(revised.ID)
	if len(h) != 1 || h[0].Label != "⬇ 下载 Writeup（ZIP）" || len(h[0].Text) != 0 {
		t.Fatalf("long report was echoed inline instead of one ZIP button: %+v", h)
	}
	data, err := os.ReadFile(path)
	check(err)
	if string(data) != long {
		t.Fatal("full report was not preserved")
	}
	_, _, err = p.Import(project.Input{ID: c.ID, Name: c.Name, Description: "v2"})
	check(err)
	check(os.WriteFile(path, []byte("old body"), 0600))
	count(revised.ID, "old body", 0)
	if len(rows(revised.ID)) != 0 {
		t.Fatal("stale report button remained after version change")
	}
}
