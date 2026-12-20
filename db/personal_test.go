package db

import (
	"testing"
)

func personalTestDB(t *testing.T) *DB {
	t.Helper()
	d, err := Open(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func personalTestConversation(t *testing.T, d *DB) *Conversation {
	t.Helper()
	c, err := d.CreateConversation("auto", "personal handoff test", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteConversation(c.ID) })
	return c
}
