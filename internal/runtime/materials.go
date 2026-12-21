package runtime

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/Autumn-27/artex/internal/project"
	"github.com/Autumn-27/norma/tool"
)

func (r *Runtime) sourceTool(files []project.Upload, batch string) tool.CoreTool {
	params := []field{
		{name: "challenge_id"},
		{name: "append_description", optional: true, description: "追加到题面末尾的用户原文"},
		{name: "hint", optional: true, description: "用户新增的提示"},
		{name: "expected_version", optional: true, min: 1, max: 1<<53 - 1, description: "conversation_get 中的材料版本。替换同名文件时必填"},
	}
	if len(files) > 0 {
		params = append(params, field{name: "upload", optional: true, description: "本条消息中的一个完整附件名，或 * 表示本条消息全部附件。省略则不导入附件"})
	}
	return spec("conversation_update", "按用户明确要求补充已有本地题目材料，保留历史版本。仅在用户明确要求替换同名文件时指定 expected_version。", params, func(a args) (any, error) {
		c, err := r.updateSource(a, files)
		if err == nil && batch != "" && a["upload"] != "" && (a["upload"] == "*" || len(files) == 1) {
			main, e := r.P.Session(r.P.Info.MainID)
			if e == nil {
				e = r.P.Discard(main, batch)
			}
			if e != nil {
				r.P.Emit("cleanup_error", "", r.P.Info.MainID, e.Error())
			}
		}
		return c, err
	})
}

// Keep the read, merge, snapshot and dispatch inside the same lock as Import.
// Only this turn's staged bytes are eligible. A file name never opens a path.
func (r *Runtime) updateSource(a args, files []project.Upload) (project.Challenge, error) {
	var c project.Challenge
	text, hint, upload := a["append_description"], a["hint"], a["upload"]
	if strings.TrimSpace(text) == "" && strings.TrimSpace(hint) == "" && upload == "" {
		return c, errors.New("请指定要补充的材料")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	c, e := r.P.Challenge(a["challenge_id"])
	if e != nil {
		return c, e
	}
	if (c.Source != "" && c.Source != "manual") || (r.P.Info.Mode == "auto" && c.ExternalID != "") {
		return c, errors.New("平台原件由比赛接口维护，不可在本地覆盖")
	}
	version := a["expected_version"]
	if version != "" && version != strconv.Itoa(c.Version) {
		return c, fmt.Errorf("题目已更新到版本 %d，请重新核对", c.Version)
	}
	in, e := r.P.Input(c.ID)
	if e != nil {
		return c, e
	}
	if strings.TrimSpace(text) != "" && in.Description != text && !strings.HasSuffix(in.Description, "\n\n"+text) {
		if in.Description != "" {
			in.Description += "\n\n"
		}
		in.Description += text
	}
	if strings.TrimSpace(hint) != "" && !slices.Contains(in.Hints, hint) {
		in.Hints = append(in.Hints, hint)
	}
	if upload != "" {
		found := false
		for _, f := range files {
			if upload != "*" && upload != f.Name {
				continue
			}
			found = true
			dst, other := in.Attachments, in.Images
			if f.Image() {
				dst, other = other, dst
			}
			if old, exists := dst[f.Name]; exists && !bytes.Equal(old, f.Data) && version == "" {
				return c, fmt.Errorf("已有同名文件 %q，确认替换时请指定 expected_version", f.Name)
			}
			if _, exists := other[f.Name]; exists {
				if version == "" {
					return c, fmt.Errorf("同名文件 %q 的类型发生变化，确认替换时请指定 expected_version", f.Name)
				}
				delete(other, f.Name)
			}
			dst[f.Name] = f.Data
		}
		if !found {
			return c, errors.New("当前消息无此附件")
		}
	}
	c, _, e = r.P.Import(in)
	if e != nil {
		return c, e
	}
	return c, r.intake(c)
}
