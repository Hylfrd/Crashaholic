package db

import (
	"fmt"
	"testing"
	"time"
)

func personalProfileFixture(t *testing.T, d *DB) (*LLMProfile, *Conversation) {
	t.Helper()
	p := &LLMProfile{Name: fmt.Sprintf("personal-profile-%d", time.Now().UnixNano()), Format: "openai", Model: "original-model", APIKey: "fixture-original-key"}
	id, err := d.SaveProfile(p)
	if err != nil {
		t.Fatal(err)
	}
	p.ID = id
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM llm_profiles WHERE id=$1`, p.ID) })
	return p, personalTestConversation(t, d)
}

func TestPersonalProfileOrdinaryConversationAllowsNextRoundEdit(t *testing.T) {
	d := personalTestDB(t)
	p, c := personalProfileFixture(t, d)
	if err := d.UpdateConversationProfile(c.ID, &p.ID); err != nil {
		t.Fatal(err)
	}
	p.Name = "ordinary conversation can edit"
	p.APIKey = ""
	if _, err := d.SaveProfile(p); err != nil {
		t.Fatal(err)
	}
	stored, err := d.ProfileByID(p.ID)
	if err != nil || stored == nil || stored.Name != p.Name || stored.APIKey != "fixture-original-key" {
		t.Fatal("ordinary edit did not preserve the stored key")
	}
}
