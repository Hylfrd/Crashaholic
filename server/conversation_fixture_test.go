package server

import (
	"context"

	"testing"

	"github.com/Autumn-27/artex/db"
)

func newConversationTestServer(t *testing.T) (*Server, *db.Conversation) {
	t.Helper()
	dsn, _, err := db.DSN()
	if err != nil {
		t.Skip("independent test SQLite not configured")
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	m := &Manager{pg: pg, dir: t.TempDir(), tasks: map[string]*Task{}}
	s := &Server{ctx: ctx, m: m, chatBusy: map[string]bool{}, chatCancel: map[string]context.CancelCauseFunc{}}
	c, err := pg.CreateConversation("auto", "background test", nil)
	if err != nil {
		pg.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		if err := pg.DeleteConversation(c.ID); err != nil {
			t.Error(err)
		}
		pg.Close()
	})
	return s, c
}
