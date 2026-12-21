package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/contest"
	"github.com/Autumn-27/artex/internal/project"
	"github.com/Autumn-27/artex/internal/settings"
)

func TestBatchIsolatesSlowMaterials(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Servers["sample"] = contest.Config{URL: "https://example.invalid/mcp"}
	p, err := project.Create(cfg.Root, "test", "manual")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	r, err := Open(t.Context(), p, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err = r.Configure("sample", "", "", nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	// The last record must be inspected before the first two requests finish.
	tail := make(chan struct{})
	ids := []string{"A", "B", "C", "D", "E", "F"}
	got := r.collectMaterials(ctx, "sample", ids, func(ctx context.Context, id string) (contest.Challenge, error) {
		item := contest.Challenge{Name: "document " + id, ID: id, Description: "original", Manifest: contest.Manifest{Known: true}}
		switch id {
		case "A", "B":
			select {
			case <-tail:
			case <-ctx.Done():
				return item, ctx.Err()
			}
			if id == "B" {
				return contest.Challenge{}, context.DeadlineExceeded
			}
			item.Manifest.Files = []contest.FileState{{Name: "note.txt", State: "missing", Reason: "附件传输超时"}}
			return item, &contest.PendingMaterials{Missing: item.Manifest.Missing()}
		case "E":
			return item, context.DeadlineExceeded
		case "F":
			close(tail)
		}
		item.Manifest.Known = false
		return item, &contest.PendingMaterials{Missing: item.Manifest.Missing()}
	})
	if ctx.Err() != nil {
		t.Fatal("slow items starved later materials")
	}
	var n int
	if err = p.DB.QueryRow("SELECT count(*) FROM material_drafts").Scan(&n); err != nil || n != 5 {
		t.Fatal(n, err)
	}
	for i, res := range got {
		if res.ExternalID != ids[i] || res.State != "pending" && i != 1 || i == 1 && res.State != "failed" {
			t.Fatal(got)
		}
	}
	cancel()
	stopped := r.collectMaterials(ctx, "sample", ids, func(ctx context.Context, id string) (contest.Challenge, error) {
		t.Error("cancelled input read")
		return contest.Challenge{}, errors.New("unexpected")
	})
	for _, res := range stopped {
		if res.State != "skipped" {
			t.Fatal(stopped)
		}
	}
}
