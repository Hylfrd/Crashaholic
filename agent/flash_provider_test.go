package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/llm"
)

func TestDeepSeekFlashModelAliases(t *testing.T) {
	for _, model := range []string{
		"deepseek-flash",
		"deepseek-v4-flash",
		"deepseek-v4.1-flash",
		"deepseek-v4.1-flash-1017",
		"deepseek-v4.1-flash-fast",
		"deepseek/deepseek-v4.1-flash",
		"ccode/deepseek-v4.1-flash",
		"CCODE/DeepSeek-V4.1-Flash-Fast",
	} {
		if !IsDeepSeekFlash(model) {
			t.Errorf("IsDeepSeekFlash(%q) = false, want true", model)
		}
	}
	for _, model := range []string{
		"", "deepseek-chat", "deepseek-v4.1-pro", "my-deepseek-flash",
		"openrouter/deepseek-v4.1-flash", "ccode/deepseek-chat",
	} {
		if IsDeepSeekFlash(model) {
			t.Errorf("IsDeepSeekFlash(%q) = true, want false", model)
		}
	}
}

func TestCcodeAliasUsesFlashProviderAdapter(t *testing.T) {
	for _, model := range []string{
		"ccode/deepseek-v4.1-flash",
		"ccode/deepseek-v4.1-flash-fast",
		"deepseek/deepseek-v4.1-flash",
	} {
		cfg := ConfigFrom("openai", model, "http://127.0.0.1:1/v1", "fixture", "")
		provider, err := cfg.NewProvider()
		if err != nil {
			t.Fatalf("%s: %v", model, err)
		}
		if _, ok := provider.(*flashProvider); !ok {
			t.Fatalf("%s provider = %T, want *flashProvider", model, provider)
		}
	}
}

func TestDisableVendorOptimizationsSkipsFlashAdapters(t *testing.T) {
	chat := ConfigFrom("openai", "ccode/deepseek-v4.1-flash", "http://127.0.0.1:1/v1", "fixture", "")
	chat.DisableVendorOptimizations = true
	provider, err := chat.NewProvider()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := provider.(*flashProvider); ok {
		t.Fatalf("vendor-neutral chat provider = %T, still used DeepSeek Flash adapter", provider)
	}
	responses := ConfigFrom("openai-responses", "deepseek/deepseek-v4.1-flash", "http://127.0.0.1:1/v1", "fixture", "")
	responses.DisableVendorOptimizations = true
	provider, err = responses.NewProvider()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := provider.(*flashResponsesProvider); ok {
		t.Fatalf("vendor-neutral responses provider = %T, still used Flash adapter", provider)
	}
}

func TestCcodeFlashProviderCompletesStreamingToolCall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, ""+
			"data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"reasoning_content\":\"check\",\"tool_calls\":[{\"index\":0,\"id\":\"call-1\",\"type\":\"function\",\"function\":{\"name\":\"echo\",\"arguments\":\"{\\\"x\\\":\"}}]},\"finish_reason\":null}]}\n\n"+
			"data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"1}\"}}]},\"finish_reason\":null}]}\n\n"+
			"data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n"+
			"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5,\"total_tokens\":15}}\n\n"+
			"data: [DONE]\n\n")
	}))
	defer srv.Close()
	cfg := ConfigFrom("openai", "ccode/deepseek-v4.1-flash", srv.URL+"/v1", "fixture", "")
	provider, err := cfg.NewProvider()
	if err != nil {
		t.Fatal(err)
	}
	req := llm.CompletionRequest{
		Messages: []llm.Message{llm.UserText("test")},
		Tools:    []llm.ToolSchema{{Name: "echo", InputSchema: map[string]any{"type": "object"}}},
	}
	acc := llm.NewAccumulator()
	sawStop := false
	for event, streamErr := range provider.Stream(context.Background(), req) {
		if streamErr != nil {
			t.Fatal(streamErr)
		}
		acc.Add(event)
		if event.Type == llm.SEMessageDelta && event.StopReason != "" {
			sawStop = true
		}
	}
	if !sawStop || acc.StopReason != "tool_use" {
		t.Fatalf("stop=%v accumulator=%q events did not complete", sawStop, acc.StopReason)
	}
	msg := acc.Message()
	uses := msg.ToolUses()
	if len(uses) != 1 || uses[0].ID != "call-1" || uses[0].Name != "echo" || !json.Valid(uses[0].Input) {
		t.Fatalf("tool call was not decoded: %+v", uses)
	}
	if acc.Usage.InputTokens != 10 || acc.Usage.OutputTokens != 5 {
		t.Fatalf("usage = %+v", acc.Usage)
	}
}

func TestFlashToolValidationReportsSafeDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name  string
		raw   string
		issue string
	}{
		{name: "empty", raw: "", issue: "empty"},
		{name: "null", raw: "null", issue: "null"},
		{name: "truncated", raw: `{"x":`, issue: "truncated"},
		{name: "array", raw: `[]`, issue: "not_object"},
		{name: "invalid", raw: `not-json`, issue: "invalid_json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateFlashTool(llm.ContentBlock{ID: "call-1", Name: "echo", Input: json.RawMessage(tc.raw)}, 3)
			var protocol *FlashProtocolError
			if !errors.As(err, &protocol) {
				t.Fatalf("err=%v, want FlashProtocolError", err)
			}
			if protocol.Code != "invalid_arguments" || protocol.ToolIndex != 3 ||
				protocol.ArgumentsBytes != len(tc.raw) || protocol.ParseIssue != tc.issue {
				t.Fatalf("protocol=%+v, want code=invalid_arguments index=3 bytes=%d issue=%s", protocol, len(tc.raw), tc.issue)
			}
			if !strings.Contains(protocol.Error(), tc.issue) || !strings.Contains(protocol.Error(), fmt.Sprintf("%d 字节", len(tc.raw))) {
				t.Fatalf("error=%q", protocol.Error())
			}
		})
	}
	if err := validateFlashTool(llm.ContentBlock{ID: "call-1", Name: "echo", Input: json.RawMessage(`{}`)}, 0); err != nil {
		t.Fatalf("valid object rejected: %v", err)
	}
	err := validateFlashTool(llm.ContentBlock{ID: "call-1", Name: "echo", Input: json.RawMessage(`{"token":"fixture-secret"`)}, 0)
	if err == nil || strings.Contains(err.Error(), "fixture-secret") {
		t.Fatalf("diagnostic leaked argument content: %v", err)
	}
}
