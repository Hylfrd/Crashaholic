package server

import (
	"context"
	"encoding/json"

	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/db"
)

// TestMain selects a temporary SQLite database, never a development database.
func newPersonalResearchTestServer(t *testing.T) (*Server, *db.Conversation) {
	t.Helper()
	return newConversationTestServer(t)
}

func personalResearchRequest(s *Server, conversationID int64, query url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/api/conversations/"+strconv.FormatInt(conversationID, 10)+"/research?"+query.Encode(), nil)
	r.SetPathValue("id", strconv.FormatInt(conversationID, 10))
	w := httptest.NewRecorder()
	s.personalResearchState(w, r)
	return w
}

type personalResearchTestResponse struct {
	Enabled bool                        `json:"enabled"`
	Version string                      `json:"version"`
	Memory  *agent.ResearchRecallResult `json:"memory"`
}

func personalResearchReadResponse(t *testing.T, w *httptest.ResponseRecorder) personalResearchTestResponse {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("research response: status=%d body=%s", w.Code, w.Body.String())
	}
	var body personalResearchTestResponse
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Version != "1.2.0" {
		t.Fatalf("unexpected research version %q", body.Version)
	}
	return body
}

func personalResearchProfile(t *testing.T, s *Server, c *db.Conversation, model string) int64 {
	t.Helper()
	id, err := s.m.pg.SaveProfile(&db.LLMProfile{
		Name: "research-fixture-" + strconv.FormatInt(c.ID, 10), Format: "openai",
		BaseURL: "http://127.0.0.1:1/v1", APIKey: "fixture-not-a-real-key", Model: model,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.UpdateConversationProfile(c.ID, &id); err != nil {
		t.Fatal(err)
	}
	c.LLMProfileID = &id
	t.Cleanup(func() {
		// The outer fixture deletes this conversation and its task afterwards.
		_ = s.m.pg.UpdateConversationProfile(c.ID, nil)
		_, _ = s.m.pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, id)
	})
	return id
}

func TestPersonalResearchReadDoesNotCreateMemory(t *testing.T) {
	s, c := newPersonalResearchTestServer(t)
	personalResearchProfile(t, s, c, "deepseek-flash")
	root := filepath.Join(s.m.dir, "sessions", s.convBusyKey(c.ID))
	body := personalResearchReadResponse(t, personalResearchRequest(s, c.ID, nil))
	if !body.Enabled || body.Memory != nil {
		t.Fatalf("fresh session should have enabled=true and memory=null: %+v", body)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("GET created a session directory or stat failed: %v", err)
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	body = personalResearchReadResponse(t, personalResearchRequest(s, c.ID, url.Values{"verify": {"true"}}))
	if body.Memory == nil || len(body.Memory.Entries) != 0 || len(body.Memory.Observations) != 0 {
		t.Fatalf("existing empty session returned unexpected memory: %+v", body.Memory)
	}
	if _, err := os.Stat(filepath.Join(root, ".research")); !os.IsNotExist(err) {
		t.Fatalf("read-only GET created research files or stat failed: %v", err)
	}
}

func TestPersonalResearchConversationIsolationAndEvidenceHealth(t *testing.T) {
	s, first := newPersonalResearchTestServer(t)
	second, err := s.m.pg.CreateConversation("auto", "separate research session", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.m.pg.DeleteConversation(second.ID); err != nil {
			t.Error(err)
		}
	})
	personalResearchProfile(t, s, first, "deepseek-flash")
	personalResearchProfile(t, s, second, "fixture-other-model")
	roots := make(map[int64]string)
	for _, c := range []*db.Conversation{first, second} {
		root := filepath.Join(s.m.dir, "sessions", s.convBusyKey(c.ID))
		roots[c.ID] = root
		if err := os.MkdirAll(root, 0700); err != nil {
			t.Fatal(err)
		}
		marker := "session-marker-" + strconv.FormatInt(c.ID, 10)
		if err := os.WriteFile(filepath.Join(root, "evidence.txt"), []byte(marker), 0600); err != nil {
			t.Fatal(err)
		}
		memory, err := agent.NewResearchMemory(root)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := memory.Record(context.Background(), agent.ResearchRecordInput{Entry: &agent.ResearchEntryInput{
			Kind: "fact", Summary: marker,
			Evidence: []agent.ResearchEvidenceInput{{Path: "evidence.txt", Description: "local fixture"}},
		}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []*db.Conversation{first, second} {
		// Extra path/root parameters cannot override the conversation-selected root.
		query := url.Values{"verify": {"true"}, "path": {roots[second.ID]}, "root": {roots[second.ID]}}
		body := personalResearchReadResponse(t, personalResearchRequest(s, c.ID, query))
		if body.Enabled != (c.ID == first.ID) {
			t.Fatalf("model capability leaked across sessions: conversation=%d enabled=%v", c.ID, body.Enabled)
		}
		if body.Memory == nil || len(body.Memory.Entries) != 1 || body.Memory.Entries[0].Summary != "session-marker-"+strconv.FormatInt(c.ID, 10) {
			t.Fatalf("wrong session memory: conversation=%d memory=%+v", c.ID, body.Memory)
		}
		if len(body.Memory.EvidenceHealth) != 1 || body.Memory.EvidenceHealth[0].Status != "current" {
			t.Fatalf("original evidence was not current: %+v", body.Memory.EvidenceHealth)
		}
	}
	if err := os.WriteFile(filepath.Join(roots[first.ID], "evidence.txt"), []byte("changed fixture evidence"), 0600); err != nil {
		t.Fatal(err)
	}
	body := personalResearchReadResponse(t, personalResearchRequest(s, first.ID, url.Values{"verify": {"true"}}))
	if body.Memory == nil || len(body.Memory.EvidenceHealth) != 1 || body.Memory.EvidenceHealth[0].Status != "changed" {
		t.Fatalf("changed evidence was not detected: %+v", body.Memory)
	}
	other := personalResearchReadResponse(t, personalResearchRequest(s, second.ID, url.Values{"verify": {"true"}}))
	if other.Memory == nil || len(other.Memory.EvidenceHealth) != 1 || other.Memory.EvidenceHealth[0].Status != "current" {
		t.Fatalf("one session's evidence change affected another: %+v", other.Memory)
	}
}

func TestPersonalResearchQueryLimitsAndMissingConversation(t *testing.T) {
	s, c := newPersonalResearchTestServer(t)
	personalResearchProfile(t, s, c, "deepseek-flash")
	for _, tc := range []struct {
		name  string
		query string
		want  int
	}{
		{"limit", strings.Repeat("a", 500), http.StatusOK},
		{"over_limit", strings.Repeat("a", 501), http.StatusBadRequest},
		{"utf8_byte_limit", strings.Repeat("界", 167), http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := personalResearchRequest(s, c.ID, url.Values{"q": {tc.query}})
			if w.Code != tc.want {
				t.Fatalf("query length=%d status=%d want=%d body=%s", len(tc.query), w.Code, tc.want, w.Body.String())
			}
		})
	}
	if w := personalResearchRequest(s, -1, nil); w.Code != http.StatusNotFound {
		t.Fatalf("missing conversation: status=%d body=%s", w.Code, w.Body.String())
	}
}
