package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/norma/agentcore"
)

func TestResearchTransportFailurePreservesCauseForEveryRole(t *testing.T) {
	cause := errors.New("dial tcp 127.0.0.1:10808: connect: connection refused")
	for _, role := range []string{"triage", "command", "solver"} {
		t.Run(role, func(t *testing.T) {
			ctx := WithResearchOptimization(t.Context(), true)
			root := t.TempDir()
			provider := &scriptedStreamProvider{err: cause}
			opts := &agentcore.Options{Provider: meterProvider(ctx, provider, nil)}
			if err := AttachResearchRuntime(ctx, opts, "", root, "inspect the fixture"); err != nil {
				t.Fatal(err)
			}
			run, err := attachCTFResearch(ctx, opts, role, "inspect the fixture")
			if err != nil || run == nil {
				t.Fatalf("attachCTFResearch: run=%v err=%v", run, err)
			}
			session := agentcore.NewSession(*opts)
			defer session.Close()
			_, err = captureCTFResearch(ctx, session, run, "inspect the fixture", nil)
			var incomplete *ResearchIncompleteError
			if !errors.As(err, &incomplete) || incomplete.Status != "failed" || !errors.Is(err, cause) {
				t.Fatalf("err=%v, want failed ResearchIncompleteError wrapping transport cause", err)
			}
			if !strings.Contains(err.Error(), "connection refused") {
				t.Fatalf("wrapped error lost cause detail: %v", err)
			}
		})
	}
}

func TestResearchMemoryFailureDegradesWithoutHardFailure(t *testing.T) {
	opts := &agentcore.Options{}
	run, err := attachCTFResearch(t.Context(), opts, "solver", "inspect")
	if err != nil || run != nil {
		t.Fatalf("run=%v err=%v, want graceful degradation", run, err)
	}
	if len(opts.SystemPrompt) == 0 || !strings.Contains(opts.SystemPrompt[len(opts.SystemPrompt)-1], "研究记忆暂不可用") {
		t.Fatal("degradation notice was not added to the prompt")
	}
}

func TestResearchMemoryQuarantinesBadStateAndKeepsEvidence(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{name: "invalid-json", raw: `{"version":1,`},
		{name: "secret-json", raw: `{"version":1,"next_id":1,"objective":"token=fixture","entries":[],"observations":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			research := filepath.Join(root, ".research")
			if err := os.MkdirAll(filepath.Join(research, "evidence"), 0700); err != nil {
				t.Fatal(err)
			}
			statePath := filepath.Join(research, "state.json")
			if err := os.WriteFile(statePath, []byte(tc.raw), 0600); err != nil {
				t.Fatal(err)
			}
			evidencePath := filepath.Join(research, "evidence", "t000001-retained.json")
			if err := os.WriteFile(evidencePath, []byte("retained evidence"), 0600); err != nil {
				t.Fatal(err)
			}
			mem, err := NewResearchMemory(root)
			if err != nil {
				t.Fatalf("NewResearchMemory should recover from a corrupt journal: %v", err)
			}
			state, err := mem.Snapshot()
			if err != nil || len(state.Entries) != 0 || len(state.Observations) != 0 {
				t.Fatalf("recovered state=%+v err=%v", state, err)
			}
			backups, err := filepath.Glob(filepath.Join(research, "state.corrupt-*.json"))
			if err != nil || len(backups) != 1 {
				t.Fatalf("backups=%v err=%v", backups, err)
			}
			original, err := os.ReadFile(backups[0])
			if err != nil || string(original) != tc.raw {
				t.Fatalf("backup changed: %q err=%v", original, err)
			}
			if got, err := os.ReadFile(evidencePath); err != nil || string(got) != "retained evidence" {
				t.Fatalf("evidence changed: %q err=%v", got, err)
			}
			goal := "fresh objective"
			if _, err := mem.Record(t.Context(), ResearchRecordInput{Objective: &goal}); err != nil {
				t.Fatalf("writing a fresh journal failed: %v", err)
			}
			if got, err := os.ReadFile(backups[0]); err != nil || string(got) != tc.raw {
				t.Fatalf("backup overwritten after new state was saved: %q err=%v", got, err)
			}
		})
	}
}

func TestResearchCredentialScannerAllowsHyphenatedHeaderNames(t *testing.T) {
	for _, safe := range []string{
		"X-Vought-Token: historical header summary",
		"response header X-Vought-Token: not present in evidence",
	} {
		if researchContainsSecret(safe) {
			t.Fatalf("false positive for %q", safe)
		}
	}
	for _, secret := range []string{
		"token: fixture", `{"token":"fixture"}`, "api_key=fixture", "password: fixture",
	} {
		if !researchContainsSecret(secret) {
			t.Fatalf("missed actual credential field %q", secret)
		}
	}
	root := t.TempDir()
	research := filepath.Join(root, ".research")
	if err := os.MkdirAll(research, 0700); err != nil {
		t.Fatal(err)
	}
	state := ResearchMemoryState{
		Version: researchMemoryVersion, Revision: 1, NextID: 2,
		Entries: []ResearchMemoryEntry{{
			ID: "r000001", Kind: "hypothesis", Summary: "Observed X-Vought-Token: header was absent", Support: "unverified",
		}},
		Observations: []ResearchToolEvidence{},
	}
	raw, _ := json.Marshal(state)
	if err := os.WriteFile(filepath.Join(research, "state.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	mem, err := NewResearchMemory(root)
	if err != nil {
		t.Fatalf("valid historical summary was rejected: %v", err)
	}
	got, err := mem.Snapshot()
	if err != nil || len(got.Entries) != 1 || !strings.Contains(got.Entries[0].Summary, "X-Vought-Token:") {
		t.Fatalf("state=%+v err=%v", got, err)
	}
}

func TestResearchEvidenceCapsRaisedTo32(t *testing.T) {
	root := t.TempDir()
	mem, err := NewResearchMemory(root)
	if err != nil {
		t.Fatal(err)
	}
	paths := make([]ResearchEvidenceInput, 33)
	for i := range paths {
		name := fmt.Sprintf("evidence-%02d.txt", i)
		if err := os.WriteFile(filepath.Join(root, name), []byte(fmt.Sprintf("file %d", i)), 0600); err != nil {
			t.Fatal(err)
		}
		paths[i] = ResearchEvidenceInput{Path: name}
	}
	if _, err := mem.Record(t.Context(), ResearchRecordInput{Entry: &ResearchEntryInput{
		Kind: "hypothesis", Summary: "too many files", Evidence: paths,
	}}); err == nil {
		t.Fatal("accepted more than 32 evidence files")
	}
	if _, err := mem.Record(t.Context(), ResearchRecordInput{Entry: &ResearchEntryInput{
		Kind: "hypothesis", Summary: "32 files", Evidence: paths[:32],
	}}); err != nil {
		t.Fatalf("rejected 32 evidence files: %v", err)
	}
	ids := make([]string, 33)
	for i := range ids {
		id, err := mem.ObserveTool("read_file", json.RawMessage(fmt.Sprintf(`{"path":"%02d"}`, i)), fmt.Sprintf("result %d", i), false)
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = id
	}
	run := &ctfResearchRun{memory: mem, now: time.Now}
	tooMany, _ := json.Marshal(map[string]any{"status": "active", "summary": "checkpoint", "handoff": "saved", "evidence_ids": ids})
	if result, err := run.statusTool().Call(t.Context(), tooMany, nil); err != nil || !result.IsError {
		t.Fatal("accepted more than 32 evidence IDs")
	}
	active, _ := json.Marshal(map[string]any{"status": "active", "summary": "checkpoint", "handoff": "saved", "evidence_ids": ids[:32]})
	if result, err := run.statusTool().Call(t.Context(), active, nil); err != nil || result.IsError {
		t.Fatalf("rejected 32 evidence IDs or active handoff checkpoint: %v %+v", err, result)
	}
}

func TestResearchRequestsHaveNoHardCap(t *testing.T) {
	mem, err := NewResearchMemory(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	run := &ctfResearchRun{memory: mem, now: time.Now, state: CTFResearchState{Status: "active", StartedAt: time.Now().UTC()}}
	for i := 0; i < 120; i++ {
		if err := run.request(t.Context()); err != nil {
			t.Fatalf("request %d failed: %v", i+1, err)
		}
	}
	if got := run.snapshot().Requests; got != 120 {
		t.Fatalf("requests=%d, want 120", got)
	}
	state, err := mem.RunState()
	if err != nil || state == nil || state.Requests != 120 {
		t.Fatalf("persisted state=%+v err=%v, want request count 120", state, err)
	}
}

func TestResearchRecordDowngradesUnsupportedClaims(t *testing.T) {
	mem, err := NewResearchMemory(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"fact", "refutation", "failure"} {
		t.Run(kind, func(t *testing.T) {
			result, err := mem.Record(t.Context(), ResearchRecordInput{Entry: &ResearchEntryInput{
				Kind: kind, Summary: "unsupported " + kind,
			}})
			if err != nil {
				t.Fatalf("Record returned error: %v", err)
			}
			if !strings.Contains(result.Notice, "按 hypothesis 保存") {
				t.Fatalf("notice missing downgrade explanation: %q", result.Notice)
			}
			state, err := mem.Snapshot()
			if err != nil || len(state.Entries) == 0 {
				t.Fatalf("state=%+v err=%v", state, err)
			}
			entry := state.Entries[len(state.Entries)-1]
			if entry.Kind != "hypothesis" || entry.Support != "unverified" {
				t.Fatalf("saved entry kind=%q support=%q, want hypothesis/unverified", entry.Kind, entry.Support)
			}
		})
	}
}

func TestResearchRecordDowngradePreservesVerifiedFactAndRepeatsNotice(t *testing.T) {
	root := t.TempDir()
	mem, err := NewResearchMemory(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "evidence.txt"), []byte("verified observation"), 0600); err != nil {
		t.Fatal(err)
	}
	fact, err := mem.Record(t.Context(), ResearchRecordInput{Entry: &ResearchEntryInput{
		Kind: "fact", Summary: "verified fact",
		Evidence: []ResearchEvidenceInput{{Path: "evidence.txt"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	req := ResearchRecordInput{
		RequestID: "replace-verified-fact",
		Entry: &ResearchEntryInput{
			Kind: "fact", Summary: "unsupported replacement", Supersedes: []string{fact.EntryID},
		},
	}
	first, err := mem.Record(t.Context(), req)
	if err != nil {
		t.Fatalf("Record returned error: %v", err)
	}
	for _, want := range []string{"按 hypothesis 保存", "不能取代已验证结论", "supersedes " + fact.EntryID} {
		if !strings.Contains(first.Notice, want) {
			t.Fatalf("notice missing %q: %q", want, first.Notice)
		}
	}
	dup, err := mem.Record(t.Context(), req)
	if err != nil {
		t.Fatalf("duplicate Record returned error: %v", err)
	}
	if !dup.Duplicate || dup.EntryID != first.EntryID {
		t.Fatalf("duplicate=%v entry=%q, want duplicate of %q", dup.Duplicate, dup.EntryID, first.EntryID)
	}
	for _, want := range []string{"按 hypothesis 保存", "不能取代已验证结论", "supersedes " + fact.EntryID} {
		if !strings.Contains(dup.Notice, want) {
			t.Fatalf("duplicate notice missing %q: %q", want, dup.Notice)
		}
	}
	state, err := mem.Snapshot()
	if err != nil || len(state.Entries) != 2 {
		t.Fatalf("state=%+v err=%v, want two entries", state, err)
	}
	replacement := state.Entries[1]
	if replacement.Kind != "hypothesis" || replacement.Support != "unverified" || len(replacement.Supersedes) != 0 {
		t.Fatalf("replacement=%+v, want unverified hypothesis with no supersedes", replacement)
	}
	visible := researchContextEntries(state.Entries)
	foundFact, foundReplacement := false, false
	for _, entry := range visible {
		foundFact = foundFact || entry.ID == fact.EntryID
		foundReplacement = foundReplacement || entry.ID == replacement.ID
	}
	if !foundFact || !foundReplacement {
		t.Fatalf("visible=%+v, want both verified fact and downgraded hypothesis", visible)
	}
	legacy := append([]ResearchMemoryEntry(nil), state.Entries...)
	legacy[1].Supersedes = []string{fact.EntryID}
	for _, entry := range researchContextEntries(legacy) {
		if entry.ID == fact.EntryID {
			return
		}
	}
	t.Fatal("legacy unverified hypothesis still hid the verified fact")
}

func TestResearchStatusEmptyStatusIsActiveCheckpoint(t *testing.T) {
	mem, err := NewResearchMemory(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	run := &ctfResearchRun{memory: mem, now: time.Now, state: CTFResearchState{Status: "active", StartedAt: time.Now().UTC()}}
	payload, _ := json.Marshal(map[string]any{"summary": "checkpoint without status", "handoff": "saved"})
	result, err := run.statusTool().Call(t.Context(), payload, nil)
	if err != nil || result.IsError {
		t.Fatalf("status checkpoint failed: err=%v result=%+v", err, result)
	}
	state, err := mem.RunState()
	if err != nil || state == nil || state.Status != "active" || state.Summary != "checkpoint without status" {
		t.Fatalf("state=%+v err=%v, want active checkpoint", state, err)
	}
	if run.handoff != "saved" {
		t.Fatalf("handoff=%q, want saved", run.handoff)
	}
}

func TestResearchStatusSchemaOnlyRequiresSummary(t *testing.T) {
	mem, err := NewResearchMemory(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	run := &ctfResearchRun{memory: mem, now: time.Now, state: CTFResearchState{Status: "active", StartedAt: time.Now().UTC()}}
	schema := run.statusTool().InputSchema()
	required, ok := schema["required"].([]string)
	if !ok || len(required) != 1 || required[0] != "summary" {
		t.Fatalf("required=%#v, want only summary", schema["required"])
	}
	props, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("properties=%#v", schema["properties"])
	}
	status, ok := props["status"].(map[string]any)
	if !ok || !strings.Contains(status["description"].(string), "active") {
		t.Fatalf("status schema missing active default description: %#v", props["status"])
	}
}
