package contest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

func verifyAttachment(name string, meta map[string]any, content []byte) error {
	if meta["size_bytes"] != nil {
		size, err := strconv.ParseInt(field(meta, "size_bytes"), 10, 64)
		if err != nil || size != int64(len(content)) {
			return fmt.Errorf("附件 %q 大小与清单不符", name)
		}
	}
	if meta["sha256"] != nil {
		sum := sha256.Sum256(content)
		if !strings.EqualFold(field(meta, "sha256"), hex.EncodeToString(sum[:])) {
			return fmt.Errorf("附件 %q SHA-256 与清单不符", name)
		}
	}
	return nil
}

// Only the configured MCP server may resolve a file reference. Never forward
// the platform credential to URLs embedded in problem descriptions.
func (c *Client) attachmentContent(ctx context.Context, d Discovery, id, name string, meta map[string]any) (map[string]any, error) {
	for _, t := range d.Tools {
		if t.Name != "read_attachment" || t.Annotations["readOnlyHint"] != true || t.Annotations["destructiveHint"] == true {
			continue
		}
		props, _ := t.InputSchema["properties"].(map[string]any)
		if _, ok := props["challenge_id"]; !ok {
			continue
		}
		arg := map[string]any{"challenge_id": id}
		if aid := field(meta, "attachment_id", "id"); aid != "" && props["attachment_id"] != nil {
			arg["attachment_id"] = aid
		} else if props["filename"] != nil {
			arg["filename"] = name
		} else {
			continue
		}
		if props["encoding"] != nil {
			arg["encoding"] = "base64"
		}
		for k, v := range arg {
			p, _ := props[k].(map[string]any)
			if p["type"] == "integer" || p["type"] == "number" {
				num, err := strconv.ParseInt(fmt.Sprint(v), 10, 64)
				if err != nil {
					return nil, errors.New("附件编号格式不匹配")
				}
				arg[k] = num
			}
		}
		b := Binding{Tool: t.Name, Fixed: arg}
		payload, err := c.call(ctx, Discovery{Mapping: map[string]Binding{"attachment": b}}, "attachment", nil)
		if err != nil {
			return nil, err
		}
		obj, ok := payload.(map[string]any)
		if !ok {
			return nil, errors.New("无法识别附件响应")
		}
		if actual := field(obj, "filename", "name"); actual != "" && actual != name {
			return nil, errors.New("返回的文件名与请求不符")
		}
		if actual := field(obj, "challenge_id"); actual != "" && actual != id {
			return nil, errors.New("附件所属题号不符")
		}
		if ref, actual := field(meta, "attachment_id", "id"), field(obj, "attachment_id"); ref != "" && actual != "" && ref != actual {
			return nil, errors.New("附件编号与清单不符")
		}
		normalizeEncoding(obj)
		if obj["requires_auth"] == false && obj["download_url"] != nil {
			return obj, nil
		}
		if obj["text"] == nil && field(obj, "base64", "data", "content_base64") == "" {
			return nil, errors.New("平台未提供内联内容，未访问下载链接")
		}
		return obj, nil
	}
	return nil, errors.New("只有附件引用，平台没有可用的只读附件接口")
}

func normalizeEncoding(obj map[string]any) {
	if content, ok := obj["content"].(string); ok {
		switch field(obj, "encoding") {
		case "base64":
			obj["base64"] = content
		case "text", "utf-8":
			obj["text"] = content
		}
	}

}

func inline(m map[string]any) bool {
	_, text := m["text"].(string)
	return text || field(m, "base64", "data", "content_base64") != ""
}
