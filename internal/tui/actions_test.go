package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/service"
	"github.com/gdamore/tcell/v2"
)

func TestStructuredFlagRowClickCopiesExactValue(t *testing.T) {
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	screen.SetSize(110, 24)
	b := board{Mode: "manual", Topics: []topic{
		{ID: "main", Name: "Main", Sessions: []session{{ID: "main", Role: "main", State: "completed"}}},
	}}
	const value = "DASCTF{abc_def-123}"
	rows := []service.HistoryEntry{{
		ID: 1, Position: 2, Label: "Flag", Text: "题目  " + value, Detail: value,
		EventKind: "flag_found", ActionKind: project.ActionCopyFlag, ActionTargetID: "flag-id", ActionCopy: value,
	}}
	lines, progress := renderHistory(rows, "main", b, false)
	a := &app{
		screen: screen, backend: &backend{}, board: b, selected: 0, member: 0,
		lines: lines, progress: progress, action: make(chan actionResult, 1),
	}
	var copied string
	a.copyText = func(_ context.Context, text string) error { copied = text; return nil }
	a.draw()
	y := -1
	for row := 0; row < a.h; row++ {
		var text strings.Builder
		for x := 0; x < a.w; {
			r, _, _, width := screen.GetContent(x, row)
			text.WriteRune(r)
			x += max(1, width)
		}
		if strings.Contains(text.String(), value) {
			y = row
			break
		}
	}
	if y < 0 {
		t.Fatal("flag row was not rendered")
	}
	a.mouse(tcell.NewEventMouse(a.side()+5, y, tcell.Button1, 0))
	select {
	case result := <-a.action:
		if result.err != nil || result.note == "" {
			t.Fatalf("copy result = %+v", result)
		}
	case <-time.After(time.Second):
		t.Fatal("clicking structured flag row did not run copy action")
	}
	if copied != value {
		t.Fatalf("copied %q, want %q", copied, value)
	}
}

func TestPlainTextWithFlagShapeHasNoAction(t *testing.T) {
	const value = "DASCTF{looks-like-a-flag}"
	rows := []service.HistoryEntry{{ID: 1, Position: 1, Label: "Main", Text: value}}
	lines, _ := renderHistory(rows, "main", board{Mode: "manual"}, false)
	var cache markdownCache
	for _, row := range cache.render(lines, 90, false, nil) {
		for _, span := range row {
			if span.action.Kind != "" {
				t.Fatalf("plain text received structured action: %+v", span)
			}
		}
	}
}

func TestWriteupZipButtonAndRelativeImagesAreClickable(t *testing.T) {
	rows := []service.HistoryEntry{
		{ID: 1, Position: 6, Label: "⬇ 下载 Writeup（ZIP）", Text: "", SessionID: "writeup-1",
			ActionKind: project.ActionDownloadArtifact, ActionTargetID: "zip-1"},
		{ID: 2, Position: 1, Label: "Writeup", SessionID: "writeup-1",
			Text: "![flag 截图](writeup-assets/pub-1/flag.png)"},
	}
	lines, _ := renderHistory(rows, "writeup", board{Mode: "manual"}, false)
	var cache markdownCache
	var zipButton, image bool
	for _, row := range cache.render(lines, 100, false, nil) {
		for _, span := range row {
			if strings.Contains(span.value, "下载 Writeup（ZIP）") {
				if span.action.Kind != project.ActionDownloadArtifact || span.action.TargetID != "zip-1" {
					t.Fatalf("zip button action = %+v", span.action)
				}
				zipButton = true
			}
			if strings.Contains(span.value, "flag 截图") {
				if span.action.Kind != project.ActionDownloadArtifactPath || span.action.TargetID != "writeup-1" || span.action.Copy != "writeup-assets/pub-1/flag.png" {
					t.Fatalf("image action = %+v", span.action)
				}
				image = true
			}
		}
	}
	if !zipButton || !image {
		t.Fatalf("zipButton=%v image=%v", zipButton, image)
	}
}

func TestArtifactMarkdownAndWriteupDownloadActions(t *testing.T) {
	rows := []service.HistoryEntry{
		{ID: 1, Position: 6, Label: "Writeup · 已发布", Text: "# 报告\n\n[下载附件](artifact:art-123) [外链](https://example.invalid/x)",
			ActionKind: project.ActionDownloadArtifact, ActionTargetID: "zip-456"},
	}
	lines, _ := renderHistory(rows, "writeup", board{Mode: "manual"}, false)
	var cache markdownCache
	var artifact, external, zipBadge bool
	for _, row := range cache.render(lines, 100, false, nil) {
		for _, span := range row {
			if strings.Contains(span.value, "下载附件") && span.action.Kind == project.ActionDownloadArtifact && span.action.TargetID == "art-123" {
				artifact = true
			}
			if strings.Contains(span.value, "外链") && span.action.Kind != "" {
				t.Fatalf("ordinary external link received action: %+v", span)
			}
			if strings.Contains(span.value, "外链") {
				external = true
			}
			if strings.Contains(span.value, "下载 ZIP") && span.action.Kind == project.ActionDownloadArtifact && span.action.TargetID == "zip-456" {
				zipBadge = true
			}
		}
	}
	if !artifact || !external || !zipBadge {
		t.Fatalf("artifact=%v external=%v zipBadge=%v", artifact, external, zipBadge)
	}
}

func TestSaveToDirectoryNeverOverwrites(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "source.zip")
	if err := os.WriteFile(src, []byte("payload"), 0600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "Downloads")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	first, err := saveToDirectory(src, dir, "报告.zip")
	if err != nil {
		t.Fatal(err)
	}
	second, err := saveToDirectory(src, dir, "报告.zip")
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatalf("second save overwrote path %q", first)
	}
	if filepath.Base(second) != "报告 (1).zip" {
		t.Fatalf("conflict filename = %q", filepath.Base(second))
	}
	for _, path := range []string{first, second} {
		data, err := os.ReadFile(path)
		if err != nil || string(data) != "payload" {
			t.Fatalf("saved file %q = %q err=%v", path, data, err)
		}
	}
}
