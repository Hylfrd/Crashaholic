package tsecbench

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/autonomy"
)

const testToken = "benchmark-secret-token"

func TestNewValidatesEndpointWithoutExposingToken(t *testing.T) {
	t.Parallel()
	for _, cfg := range []Config{
		{BaseURL: "", Token: testToken},
		{BaseURL: "https://example.invalid?token=" + testToken, Token: testToken},
		{BaseURL: "http://example.com", Token: testToken},
		{BaseURL: "https://example.invalid", Token: ""},
	} {
		if _, err := New(cfg); err == nil {
			t.Fatalf("New(%q) accepted invalid config", cfg.BaseURL)
		} else if strings.Contains(err.Error(), testToken) {
			t.Fatalf("configuration error exposed token: %v", err)
		}
	}
	if _, err := New(Config{BaseURL: "http://127.0.0.1:8080", Token: testToken}); err != nil {
		t.Fatalf("loopback HTTP was rejected: %v", err)
	}
}

func TestSnapshotNormalizesChallenges(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/openapi/v1/challenges" {
			t.Fatalf("request = %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("BENCHMARK_TOKEN"); got != testToken {
			t.Fatalf("token header = %q", got)
		}
		_, _ = w.Write([]byte(`[
		  {"unique_code":"web-1","description":"read and exploit","difficulty":"easy","level":1,
		   "total_score":100,"flag_count":2,"correct_flag_count":1,"is_completed":false,
		   "container_status":"available","container_addr":["10.0.0.5:8080"]},
		  {"unique_code":"crypto-2","description":null,"difficulty":"hard","level":3,
		   "total_score":200,"flag_count":1,"correct_flag_count":0,"is_completed":false,
		   "container_status":"stopped","container_addr":[]}
		]`))
	}))
	defer server.Close()
	deadline := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	client, err := New(Config{BaseURL: server.URL, Token: testToken, Deadline: deadline, Client: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	got, err := client.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.Provider != "tsecbench" || !got.Deadline.Equal(deadline) || got.TotalScore != 300 || got.TotalFlags != 3 {
		t.Fatalf("snapshot = %+v", got)
	}
	if len(got.Challenges) != 2 || got.Challenges[0].Name != "web-1" ||
		got.Challenges[0].Description != "read and exploit" ||
		len(got.Challenges[0].ContainerAddresses) != 1 {
		t.Fatalf("first challenge = %+v", got.Challenges)
	}
	if got.Challenges[1].Description != "" {
		t.Fatalf("null description = %q", got.Challenges[1].Description)
	}
}

func TestEnvironmentAndHintOperations(t *testing.T) {
	t.Parallel()
	var startCalls, closeCalls, hintCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("BENCHMARK_TOKEN") != testToken {
			t.Fatalf("missing auth header")
		}
		switch r.URL.Path {
		case "/openapi/v1/challenges/start":
			startCalls.Add(1)
			if r.Method != http.MethodPost || r.URL.Query().Get("unique_code") != "web-1" {
				t.Fatalf("start request = %s %s", r.Method, r.URL.String())
			}
			_, _ = w.Write([]byte(`{"unique_code":"web-1","container_addr":["10.0.0.6:443"]}`))
		case "/openapi/v1/challenges/close":
			closeCalls.Add(1)
			if r.Method != http.MethodPost || r.URL.Query().Get("unique_code") != "web-1" {
				t.Fatalf("close request = %s %s", r.Method, r.URL.String())
			}
			_, _ = w.Write([]byte(`{"unique_code":"web-1","closed":true}`))
		case "/openapi/v1/challenges/hint":
			hintCalls.Add(1)
			if r.Method != http.MethodGet || r.URL.Query().Get("unique_code") != "web-1" {
				t.Fatalf("hint request = %s %s", r.Method, r.URL.String())
			}
			_, _ = w.Write([]byte(`{"unique_code":"web-1","hint":"inspect the signed cookie"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := New(Config{BaseURL: server.URL, Token: testToken, Client: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	env, err := client.StartEnvironment(context.Background(), "web-1")
	if err != nil || env.State != "available" || len(env.Addresses) != 1 {
		t.Fatalf("start = %+v, %v", env, err)
	}
	if err := client.CloseEnvironment(context.Background(), "web-1"); err != nil {
		t.Fatal(err)
	}
	hint, err := client.RedeemHint(context.Background(), "web-1")
	if err != nil || hint.Text != "inspect the signed cookie" {
		t.Fatalf("hint = %+v, %v", hint, err)
	}
	if startCalls.Load() != 1 || closeCalls.Load() != 1 || hintCalls.Load() != 1 {
		t.Fatalf("calls = start %d close %d hint %d", startCalls.Load(), closeCalls.Load(), hintCalls.Load())
	}
}

func TestSubmitFlagVerdicts(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/openapi/v1/challenges/submit" {
			t.Fatalf("request = %s %s", r.Method, r.URL.Path)
		}
		var body struct {
			Challenge string `json:"unique_code"`
			Flag      string `json:"flag"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		switch body.Flag {
		case "final":
			_, _ = w.Write([]byte(`{"correct":true,"awarded":50,"cumulative_score":100,
			  "correct_flag_count":2,"total_flag_count":2,"matched_flag_index":1}`))
		case "wrong":
			_, _ = w.Write([]byte(`{"correct":false,"awarded":0,"cumulative_score":50,
			  "correct_flag_count":1,"total_flag_count":2,"matched_flag_index":null}`))
		default:
			http.Error(w, "unexpected flag", http.StatusBadRequest)
		}
	}))
	defer server.Close()
	client, err := New(Config{BaseURL: server.URL, Token: testToken, Client: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := client.SubmitFlag(context.Background(), "web-1", "final")
	if err != nil {
		t.Fatal(err)
	}
	if !accepted.Correct || !accepted.Complete || accepted.MatchedFlagIndex == nil ||
		*accepted.MatchedFlagIndex != 1 || accepted.CumulativeScore != 100 ||
		accepted.Receipt == "" {
		t.Fatalf("accepted = %+v", accepted)
	}
	wrong, err := client.SubmitFlag(context.Background(), "web-1", "wrong")
	if err != nil {
		t.Fatal(err)
	}
	if wrong.Correct || wrong.Complete || wrong.MatchedFlagIndex != nil || wrong.CorrectFlagCount != 1 {
		t.Fatalf("wrong = %+v", wrong)
	}
}

func TestDuplicateSubmissionReconcilesSnapshot(t *testing.T) {
	t.Parallel()
	var snapshots atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/openapi/v1/challenges/submit":
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"code":"duplicate","message":"already solved","detail":{}}`))
		case "/openapi/v1/challenges":
			snapshots.Add(1)
			_, _ = w.Write([]byte(`[{"unique_code":"web-1","description":"x","difficulty":"easy","level":1,
			  "total_score":100,"flag_count":2,"correct_flag_count":1,"is_completed":false,
			  "container_status":"available","container_addr":[]}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := New(Config{BaseURL: server.URL, Token: testToken, Client: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	got, err := client.SubmitFlag(context.Background(), "web-1", "flag{known}")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Correct || !got.Duplicate || got.Complete || got.CorrectFlagCount != 1 ||
		got.TotalFlagCount != 2 || !strings.Contains(got.Receipt, `"duplicate"`) {
		t.Fatalf("duplicate result = %+v", got)
	}
	if snapshots.Load() != 1 {
		t.Fatalf("snapshots = %d", snapshots.Load())
	}
}

func TestPlatformErrorsPreserveRetryClassification(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"code":"resource_unavailable","message":"try later","detail":{}}`))
	}))
	defer server.Close()
	client, err := New(Config{BaseURL: server.URL, Token: testToken, Client: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.StartEnvironment(context.Background(), "web-1")
	var platform *autonomy.PlatformError
	if !errors.As(err, &platform) {
		t.Fatalf("error type = %T %v", err, err)
	}
	if platform.Status != http.StatusServiceUnavailable || platform.Code != "resource_unavailable" ||
		!platform.Retryable || strings.Contains(err.Error(), testToken) {
		t.Fatalf("platform error = %+v", platform)
	}
}
