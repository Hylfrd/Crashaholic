package toolmcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestScreenshotRoundTrip(t *testing.T) {
	var raw bytes.Buffer
	if err := png.Encode(&raw, image.NewRGBA(image.Rect(0, 0, 27, 11))); err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString(raw.Bytes())
	for _, tt := range []struct {
		protocol, model  string
		deferred, vision bool
	}{
		{"openai", "fixture", false, true},
		{"openai", "ccode/deepseek-v4.1-flash", true, true},
		{"openai-responses", "fixture", false, true},
		{"openai-responses", "ccode/deepseek-v4.1-flash", true, true},
		{"anthropic", "fixture", true, true},
		{"openai", "text-only", true, false},
	} {
		t.Run(tt.protocol+"-"+tt.model, func(t *testing.T) {
			fn, err := buildTool("fixture", &mcp.Tool{Name: "screen", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolParams) (*mcp.CallToolResult, error) {
				content := []mcp.Content{&mcp.ImageContent{MIMEType: "image/png", Data: raw.Bytes()}}
				if tt.deferred {
					content = append(content, &mcp.TextContent{Text: "screen label"})
				}
				return &mcp.CallToolResult{Content: content}, nil
			}, true)
			if err != nil {
				t.Fatal(err)
			}
			args := "{}"
			if tt.deferred {
				args = fmt.Sprintf(`{"tool_name":%q,"params":{}}`, fn.Name())
				fn = tool.NewExecuteExtraTool(tool.NewRegistry(fn), tool.NewUnlockSet(fn.Name()))
			}
			tools := []tool.CoreTool{fn}
			requestCount := int32(2)
			if tt.protocol == "openai" {
				requestCount = 3
				tools = append(tools, tool.Build(tool.Spec{Name: "click", Description: "advance screen", Schema: map[string]any{"type": "object"}, Run: func(context.Context, json.RawMessage, *tool.ToolContext) (tool.Result, error) {
					return tool.Text("screen changed"), nil
				}}))
			}
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				n := requests.Add(1)
				if n == 2 {
					s := string(body)
					if !strings.Contains(s, "screenshots/") || !strings.Contains(s, "27×11") || tt.deferred && !strings.Contains(s, "screen label") {
						t.Errorf("tool result metadata missing")
					}
					if strings.Contains(s, encoded) != tt.vision {
						t.Errorf("image sent=%v want %v", strings.Contains(s, encoded), tt.vision)
					}
					if tt.vision {
						kind := map[string]string{"openai": "image_url", "openai-responses": "input_image", "anthropic": "image"}[tt.protocol]
						if !strings.Contains(s, `"type":"`+kind+`"`) || strings.Count(s, encoded) != 1 {
							t.Errorf("invalid image block for %s", tt.protocol)
						}
					}
				}
				switch tt.protocol {
				case "openai":
					if n == 1 {
						fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"shot","type":"function","function":{"name":%q,"arguments":%q}}]},"finish_reason":"tool_calls"}]}`, fn.Name(), args)
					} else if n == 2 {
						io.WriteString(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"advance","type":"function","function":{"name":"click","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`)
					} else {
						if !bytes.Contains(body, []byte("screen changed")) || bytes.Contains(body, []byte(encoded)) {
							t.Error("expected click result without a stale screenshot")
						}
						io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}]}`)
					}
				case "openai-responses":
					if n == 1 {
						fmt.Fprintf(w, `{"status":"completed","output":[{"type":"function_call","call_id":"shot","name":%q,"arguments":%q}]}`, fn.Name(), args)
					} else {
						io.WriteString(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}]}`)
					}
				case "anthropic":
					if n == 1 {
						fmt.Fprintf(w, `{"type":"message","content":[{"type":"tool_use","id":"shot","name":%q,"input":%s}],"stop_reason":"tool_use"}`, fn.Name(), args)
					} else {
						io.WriteString(w, `{"type":"message","content":[{"type":"text","text":"done"}],"stop_reason":"end_turn"}`)
					}
				}
			}))
			defer srv.Close()
			cfg := agent.ConfigFrom(tt.protocol, tt.model, srv.URL, "fake", "")
			cfg.Stream = false
			cfg.Vision = tt.vision
			turn := agent.LocalTurn{ID: "main-test", Role: "main", WorkDir: t.TempDir(), TranscriptDir: t.TempDir(), Tools: tools, Message: "Read screen"}
			text, err := agent.RunLocal(t.Context(), cfg, turn)
			if err != nil || text != "done" || requests.Load() != requestCount {
				t.Fatalf("text=%q requests=%d err=%v", text, requests.Load(), err)
			}
			files, err := os.ReadDir(filepath.Join(turn.WorkDir, "screenshots"))
			if err != nil || len(files) != 1 {
				t.Fatalf("files=%v err=%v", files, err)
			}
			saved, err := os.ReadFile(filepath.Join(turn.WorkDir, "screenshots", files[0].Name()))
			if err != nil || !bytes.Equal(saved, raw.Bytes()) {
				t.Fatal("screenshot not retained verbatim")
			}
			if err := filepath.WalkDir(turn.TranscriptDir, func(path string, d os.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				data, err := os.ReadFile(path)
				if bytes.Contains(data, []byte(encoded)) {
					t.Error("pixels leaked into transcript")
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestMCPFrameFitsMaximumToolImageBatch(t *testing.T) {
	const imageLimit = 3 << 20
	const batchImages = 4
	encoded := base64.StdEncoding.EncodedLen(imageLimit * batchImages)
	if maxFrame < encoded+64<<10 {
		t.Fatalf("MCP frame %d bytes cannot fit %d base64 images (%d bytes plus JSON framing)", maxFrame, batchImages, encoded)
	}
}
