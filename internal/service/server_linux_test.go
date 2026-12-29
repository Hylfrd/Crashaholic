package service

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/project"
)

// Use an isolated root and the in-process listener. Never call Ensure here:
// it would spawn a copy of the test binary instead of the CLI.
func TestLocalServiceRestart(t *testing.T) {
	c := Client{Root: t.TempDir()}
	start := func() func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		t.Cleanup(cancel)
		done := make(chan error, 1)
		go func() { done <- c.serve(ctx) }()
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for !c.Online() {
			select {
			case err := <-done:
				t.Fatalf("service stopped at boot: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-ticker.C:
			}
		}
		return func() {
			t.Helper()
			if err := c.Call(Request{Action: "shutdown"}, nil); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal("service did not release its resources")
			}
			if !c.stopped() || c.Online() {
				t.Fatal("service retained its lock or socket")
			}
		}
	}
	stop := start()
	if err := c.serve(t.Context()); err == nil {
		t.Fatal("duplicate listener was accepted")
	}
	var info project.Info
	if err := c.Call(Request{Action: "create", Mode: "manual", Project: "fixture"}, &info); err != nil {
		t.Fatal(err)
	}
	if err := c.Call(Request{Action: "resume", Project: info.ID}, nil); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			var opened Opened
			if err := c.Call(Request{Action: "open", Project: info.Name}, &opened); err != nil || opened.ID != info.ID {
				t.Errorf("could not reattach by name: %s %v", opened.ID, err)
			}
		})
	}
	wg.Wait()
	check := func(paused bool) {
		t.Helper()
		var state Status
		if err := c.Call(Request{Action: "status"}, &state); err != nil {
			t.Fatal(err)
		}
		if len(state.Projects) != 1 || state.Projects[0].Info != info || state.Projects[0].Options.Paused != paused || state.Projects[0].Error != "" {
			t.Fatalf("unexpected state: %+v", state)
		}
	}
	check(false)
	stop()
	stop = start()
	check(true)
	stop()
}
