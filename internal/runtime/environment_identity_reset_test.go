package runtime

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func TestValidateEnvironmentIdentity(t *testing.T) {
	good := json.RawMessage(`{"container_addr":["10.0.0.1:80"],"unique_code":"a-13"}`)
	if err := validateEnvironmentIdentity("a-13", good); err != nil {
		t.Fatalf("matching identity rejected: %v", err)
	}
	wrong := json.RawMessage(`{"data":{"container_addr":["10.0.0.1:80"],"unique_code":"a-15"}}`)
	if err := validateEnvironmentIdentity("a-13", wrong); err == nil || !strings.Contains(err.Error(), "a-15") {
		t.Fatalf("cross-challenge environment was accepted: %v", err)
	}
	opaque := json.RawMessage(`{"host":"127.0.0.1","port":31337}`)
	if err := validateEnvironmentIdentity("local-case", opaque); err != nil {
		t.Fatalf("opaque manual environment rejected: %v", err)
	}
	slug := json.RawMessage(`{"target":{"slug":"other-case"}}`)
	if err := validateEnvironmentIdentity("case-one", slug); err == nil {
		t.Fatal("mismatched slug was accepted when canonical identifiers were absent")
	}
}

func TestChallengeRegistrationRejectsCrossBoundEnvironment(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Providers["fixture"] = settings.Provider{Protocol: "openai", BaseURL: "http://localhost/v1"}
	cfg.Models["default"] = settings.Model{ProviderID: "fixture", Name: "fixture"}
	cfg.Servers["fixture"] = contest.Config{URL: "http://fixture.invalid"}
	p, err := project.Create(cfg.Root, "cross-bound-environment", "manual")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	r, err := Open(t.Context(), p, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	if err := r.Configure("fixture", "", "", nil); err != nil {
		t.Fatal(err)
	}
	index := newObservationIndex(p, "fixture")
	listText := `{"challenges":[{"unique_code":"a-13","description":"a-13 description"}]}`
	var listData any
	if err := json.Unmarshal([]byte(listText), &listData); err != nil {
		t.Fatal(err)
	}
	listRef := index.add("list_challenges", json.RawMessage(`{}`), listText, listData)
	envText := `{"container_addr":["10.0.0.1:80"],"unique_code":"a-15"}`
	var envData any
	if err := json.Unmarshal([]byte(envText), &envData); err != nil {
		t.Fatal(err)
	}
	envRef := index.add("start_challenge", json.RawMessage(`{"unique_code":"a-15"}`), envText, envData)
	var spec registrationSpec
	if err := json.Unmarshal([]byte(`{
 "external_id":{"from":"/challenges/0/unique_code"},
 "name":{"from":"/challenges/0/unique_code"},
 "description":{"from":"/challenges/0/description"},
 "environment":{"from":"","observation_ref":"`+envRef+`"}
}`), &spec); err != nil {
		t.Fatal(err)
	}
	if _, err := r.challengeFromObservation(t.Context(), "fixture", index, listRef, spec); err == nil ||
		!strings.Contains(err.Error(), "不匹配") {
		t.Fatalf("registration accepted another challenge's environment: %v", err)
	}
	var challenges int
	if err := p.DB.QueryRow(`SELECT count(*) FROM challenges`).Scan(&challenges); err != nil {
		t.Fatal(err)
	}
	if challenges != 0 {
		t.Fatalf("rejected registration still created %d challenge(s)", challenges)
	}
}

func TestEnvironmentResetClearsBadSlotAndRequeues(t *testing.T) {
	r, p := openCollabRuntime(t, "auto")
	unpauseHeld(t, r)
	if _, err := p.DB.Exec(`UPDATE options SET server='fixture',paused=0,manual_start=1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	c := importCollabChallenge(t, r, "a-13", "a-13")
	if _, err := r.RequestEnvironment(triageFor(t, r, c.ID).ID, "need pydash target", "static done", "http"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.DB.Exec(`UPDATE environment_policy SET max_environments=1,lease_ms=0 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	allocated, err := r.AllocateEnvironment("fixture", c.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	leaseID, _ := allocated["lease_id"].(string)
	if leaseID == "" {
		t.Fatalf("fixture allocation had no lease: %+v", allocated)
	}
	if _, _, err := p.SetEnvironmentSlot(c.ID, "primary", "ready", "provided",
		`{"container_addr":["10.0.0.8:80"],"unique_code":"a-15"}`, "wrong binding", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.DB.Exec(`UPDATE challenge_environment SET state='ready',ready=1 WHERE challenge_id=? AND version=?`, c.ID, c.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := p.DB.Exec(`UPDATE challenge_control SET reason=?,detail='wrong binding' WHERE challenge_id=?`, ReasonWaitingEnvironment, c.ID); err != nil {
		t.Fatal(err)
	}
	result, err := r.ResetEnvironment("fixture", "a-13", "a-13 ready slot was a-15")
	if err != nil {
		t.Fatal(err)
	}
	if result["status"] != "queued" || result["external_id"] != "a-13" {
		t.Fatalf("reset result=%+v", result)
	}
	if result["released_lease_id"] != leaseID {
		t.Fatalf("reset released lease=%v want %s", result["released_lease_id"], leaseID)
	}
	slot, err := p.EnvironmentSlot(c.ID, "primary")
	if err != nil || slot.State != "missing" || slot.Connection != "" {
		t.Fatalf("bad slot survived reset: %+v err=%v", slot, err)
	}
	env, err := r.readEnvironment(c.ID, c.Version)
	if err != nil || env.State != "queued" || env.LeaseID != "" {
		t.Fatalf("environment was not requeued: %+v err=%v", env, err)
	}
	control, err := r.control(c.ID)
	if err != nil || control.Reason != ReasonWaitingEnvironment || !strings.Contains(control.Detail, "reset") &&
		!strings.Contains(control.Detail, "a-13 ready slot") {
		t.Fatalf("control=%+v err=%v", control, err)
	}
}
