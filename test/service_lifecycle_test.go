package test

import (
	"context"
	"testing"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/project"
	rt "github.com/Autumn-27/artex/internal/runtime"
	"github.com/Autumn-27/artex/internal/settings"
)

func TestServiceColdStartHoldsQueue(t *testing.T) {
	for _, mode := range []string{"manual", "auto"} {
		t.Run(mode, func(t *testing.T) {
			cfg, err := settings.Load(t.TempDir())
			check(t, err)
			cfg.Models["default"] = settings.Model{Provider: "openai", Name: "fixture"}
			p, err := project.Create(cfg.Root, "saved", mode)
			check(t, err)
			defer p.Close()
			turns := make(chan agent.LocalTurn, 6)
			run := func(ctx context.Context, _ agent.Config, turn agent.LocalTurn) (string, error) {
				turns <- turn
				return "done", nil
			}
			r, err := rt.OpenPaused(t.Context(), p, cfg, run)
			check(t, err)
			r.Close()
			// Simulate a crash inside an active schedule with an existing Main request.
			_, err = p.DB.Exec("UPDATE options SET paused=0,start_ms=?,end_ms=?", time.Now().Add(-time.Hour).UnixMilli(), time.Now().Add(time.Hour).UnixMilli())
			check(t, err)
			_, err = p.DB.Exec("INSERT INTO turns(session_id,message,queued_ms,request_key) VALUES(?,?,?,?)", p.Info.MainID, "old", 1, "user:before")
			check(t, err)
			r, err = rt.OpenPaused(t.Context(), p, cfg, run)
			check(t, err)
			defer r.Close()
			o, err := r.Options()
			check(t, err)
			if !o.Paused || r.Pause(false) == nil {
				t.Fatal("service cold start was not held for operator")
			}
			_, err = r.SendFiles("main", "new", nil)
			check(t, err)
			if v := receiveTurn(t, turns); v.Message != "new" {
				t.Fatalf("replayed old queue while paused: %q", v.Message)
			}
			if mode == "manual" {
				if o, err := r.Options(); err != nil || o.Paused {
					t.Fatal("operator message did not start manual project", err)
				}
				if v := receiveTurn(t, turns); v.Message != "old" {
					t.Fatal("lost queued message")
				}
			} else if o, err := r.Options(); err != nil || !o.Paused {
				t.Fatal("automatic project started from message", err)
			}
		})
	}
}
