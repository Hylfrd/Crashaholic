package agent

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/Autumn-27/norma/llm"
)

// Norma's prompt is textual. Attach image blocks after it has encoded the
// prompt, leaving the saved text transcript and tool arguments untouched.
type visionTransport struct {
	base                    http.RoundTripper
	endpoint, key, textType string
	images                  []any
	format                  llm.Format
	tools                   *turnImages
}

func newVisionTransport(base http.RoundTripper, c Config) (*visionTransport, error) {
	t := &visionTransport{base: base, key: "messages", textType: "text", format: c.Format, tools: c.toolImages}
	// Match the SDK and Flash defaults, including the provider's path prefix.
	root := c.BaseURL
	if root == "" {
		switch {
		case c.Format == llm.FormatAnthropic:
			root = os.Getenv("ANTHROPIC_BASE_URL")
			if root == "" {
				root = "https://api.anthropic.com"
			}
		case c.Format == llm.FormatOpenAIResponses && !c.DisableVendorOptimizations && IsDeepSeekFlash(c.Model):
			root = "https://api.deepseek.com"
		default:
			root = os.Getenv("OPENAI_BASE_URL")
			if root == "" {
				root = "https://api.openai.com/v1"
			}
		}
	}
	switch c.Format {
	case llm.FormatAnthropic:
		t.endpoint = root + "/v1/messages"
	case llm.FormatOpenAIResponses:
		if !c.DisableVendorOptimizations && IsDeepSeekFlash(c.Model) {
			root = strings.TrimRight(root, "/")
		}
		t.endpoint = root + "/responses"
		t.key, t.textType = "input", "input_text"
	case llm.FormatOpenAI:
		t.endpoint = root + "/chat/completions"
	default:
		return nil, errors.New("当前模型协议不支持图片")
	}
	for _, img := range c.Images {
		mime := http.DetectContentType(img)
		switch mime {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
		default:
			return nil, errors.New("图片格式须为 PNG、JPEG、GIF 或 WebP")
		}
		t.images = append(t.images, t.imageBlock(img))
	}
	return t, nil
}

func (t *visionTransport) imageBlock(img []byte) map[string]any {
	mime := http.DetectContentType(img)
	data := base64.StdEncoding.EncodeToString(img)
	switch t.format {
	case llm.FormatAnthropic:
		return map[string]any{"type": "image", "source": map[string]string{"type": "base64", "media_type": mime, "data": data}}
	case llm.FormatOpenAIResponses:
		return map[string]any{"type": "input_image", "image_url": "data:" + mime + ";base64," + data}
	default:
		return map[string]any{"type": "image_url", "image_url": map[string]string{"url": "data:" + mime + ";base64," + data}}
	}
}

func (t *visionTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodPost || req.Body == nil || req.Response != nil || req.URL.String() != t.endpoint {
		return t.base.RoundTrip(req)
	}
	images := t.tools.snapshot()
	if len(images) == 0 && len(t.images) == 0 {
		return t.base.RoundTrip(req)
	}
	data, err := io.ReadAll(req.Body)
	req.Body.Close()
	if err != nil {
		return nil, err
	}
	var body map[string]any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber() // Tool schemas and tool inputs can contain large integers.
	if err := dec.Decode(&body); err != nil {
		return nil, err
	}
	attached := len(t.images) > 0 && t.attach(body)
	if t.attachToolImages(body, images) || attached {
		data, err = json.Marshal(body)
		if err != nil {
			return nil, err
		}
	}
	copy := req.Clone(req.Context())
	copy.ContentLength = int64(len(data))
	copy.Header.Del("Content-Length")
	copy.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil }
	copy.Body, _ = copy.GetBody()
	return t.base.RoundTrip(copy)
}

func (t *visionTransport) attach(body map[string]any) bool {
	messages, _ := body[t.key].([]any)
	for i := len(messages) - 1; i >= 0; i-- {
		msg, _ := messages[i].(map[string]any)
		if msg["role"] != "user" {
			continue
		}
		blocks, _ := msg["content"].([]any)
		if s, ok := msg["content"].(string); ok {
			blocks = []any{map[string]any{"type": t.textType, "text": s}}
		}
		for _, raw := range blocks {
			block, _ := raw.(map[string]any)
			text, _ := block["text"].(string)
			if block["type"] == t.textType && strings.Contains(text, "[附图]") {
				msg["content"] = append(blocks, t.images...)
				return true
			}
		}
		// Don't turn an earlier conversation's attachment marker into a target.
		return false
	}
	return false
}
