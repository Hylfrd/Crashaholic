package agent

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCheckModelHealthUsesSingleCompletion(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	cfg := ConfigFrom("openai", "fixture", server.URL, "fixture", "")
	cfg.Stream = true
	if err := CheckModelHealth(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("health calls=%d, want 1", calls)
	}
}

func TestCheckModelHealthReportsUpstreamFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	cfg := ConfigFrom("openai", "fixture", server.URL, "fixture", "")
	if err := CheckModelHealth(t.Context(), cfg); err == nil {
		t.Fatal("503 health probe succeeded")
	}
}
