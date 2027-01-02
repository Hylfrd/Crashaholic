package runtime

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/project"
	vpnmanager "github.com/Hylfrd/Crashaholic/internal/vpn"
)

func uploadFileRefs(files []project.Upload) []project.FileRef {
	out := make([]project.FileRef, 0, len(files))
	for _, f := range files {
		out = append(out, project.FileRef{
			Name: f.Name, Size: f.Size, SHA256: f.SHA256, Image: f.Image(), Path: f.Path,
		})
	}
	return out
}

func selectUploads(files []project.Upload, selector string) ([]project.Upload, error) {
	selector = strings.TrimSpace(selector)
	rejectVPN := func(selected []project.Upload) ([]project.Upload, error) {
		for _, file := range selected {
			if vpnmanager.IsConfigName(file.Name) {
				return nil, errors.New("OpenVPN 配置包含私有密钥；请直接使用 vpn_import，不能登记为题面材料")
			}
		}
		return selected, nil
	}
	if selector == "" || selector == "*" {
		return rejectVPN(append([]project.Upload(nil), files...))
	}
	for _, f := range files {
		if f.Name == selector {
			return rejectVPN([]project.Upload{f})
		}
	}
	return nil, fmt.Errorf("当前附件批次没有 %q", selector)
}

func (r *Engine) resolveUploadBatch(ref string, fallbackFiles []project.Upload) ([]project.Upload, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return append([]project.Upload(nil), fallbackFiles...), nil
	}
	main, err := r.P.Session(r.P.Info.MainID)
	if err != nil {
		return nil, err
	}
	return r.P.Uploads(main, ref)
}

func (r *Engine) conversationCreateTool(server, userText, defaultBatch string, defaultFiles []project.Upload) tool.CoreTool {
	params := []field{
		{name: "name", description: "本地题目名称。"},
		{name: "description", description: "题面原文或清晰的本地材料说明。"},
		{name: "category", description: "本地分类。"},
		{name: "upload_ref", optional: true, description: "已持久化上传批次的 upload_ref；后续轮仍可使用。省略时使用本轮附件批次。"},
		{name: "upload", optional: true, description: "从上传批次选取一个文件名，或 * 表示全部；已有 upload_ref 时默认 *。"},
	}
	return spec("conversation_create", "登记用户明确提供的本地新题，返回题号和版本。可引用本轮附件或任何持久化的 upload_ref。已排队不表示已经运行。", params, func(a args) (any, error) {
		ref := strings.TrimSpace(a["upload_ref"])
		files := defaultFiles
		if ref == "" && defaultBatch != "" {
			ref = defaultBatch
		}
		if ref != defaultBatch || files == nil {
			var err error
			files, err = r.resolveUploadBatch(ref, nil)
			if err != nil {
				return nil, err
			}
		}
		selected := []project.Upload{}
		if len(files) > 0 {
			selector := strings.TrimSpace(a["upload"])
			if selector == "" {
				selector = "*"
			}
			var err error
			selected, err = selectUploads(files, selector)
			if err != nil {
				return nil, err
			}
		}
		if err := r.checkLocalInput(server, userText, a, selected); err != nil {
			return nil, err
		}
		c, _, err := r.Import(project.Input{
			Source: "manual", Name: a["name"], Description: a["description"], Category: a["category"],
			Files: uploadFileRefs(selected),
		})
		if err != nil {
			return nil, err
		}
		if ref != "" {
			r.P.MarkUploadConsumed(ref)
		}
		return c, nil
	})
}

func (r *Engine) conversationUpdateTool(defaultBatch string, defaultFiles []project.Upload) tool.CoreTool {
	params := []field{
		{name: "challenge_id"},
		{name: "append_description", optional: true, description: "追加到题面末尾的用户原文。平台题只增加到本地补充层，不改平台原件。"},
		{name: "hint", optional: true, description: "用户新增的提示。"},
		{name: "expected_version", optional: true, min: 1, max: 1<<53 - 1, description: "conversation_get 中的材料版本。替换本地同名文件时必填。"},
		{name: "upload_ref", optional: true, description: "已持久化上传批次的 upload_ref；省略时可使用本轮附件。"},
		{name: "upload", optional: true, description: "批次中的一个完整附件名，或 * 表示全部。"},
	}
	return spec("conversation_update", "按用户明确要求补充已有题目材料并保留历史版本。平台原件不可覆盖或删除：平台题的新材料会写入独立本地补充层并合并成新版本；刷新平台原件时自动保留。仅本地题明确替换同名文件时指定 expected_version。", params, func(a args) (any, error) {
		ref := strings.TrimSpace(a["upload_ref"])
		selector := strings.TrimSpace(a["upload"])
		var files []project.Upload
		if ref != "" {
			var err error
			files, err = r.resolveUploadBatch(ref, nil)
			if err != nil {
				return nil, err
			}
			if selector == "" {
				selector = "*"
			}
		} else if selector != "" {
			if defaultBatch == "" {
				return nil, errors.New("本轮没有附件；后续轮请传 upload_ref")
			}
			ref, files = defaultBatch, defaultFiles
		}
		selected, err := selectUploads(files, selector)
		if err != nil {
			return nil, err
		}
		a["upload"] = selector
		c, err := r.updateSource(a, selected)
		if err == nil && ref != "" {
			r.P.MarkUploadConsumed(ref)
		}
		return c, err
	})
}

// updateSource keeps manual updates and immutable platform supplements on the
// same path. Platform snapshots are never overwritten; their local layers are
// carried forward on every refresh.
func (r *Engine) updateSource(a args, files []project.Upload) (project.Challenge, error) {
	var c project.Challenge
	text, hint, upload := a["append_description"], a["hint"], a["upload"]
	if strings.TrimSpace(text) == "" && strings.TrimSpace(hint) == "" && strings.TrimSpace(upload) == "" {
		return c, errors.New("请指定要补充的材料")
	}
	selected, err := selectUploads(files, upload)
	if err != nil {
		return c, err
	}
	if strings.TrimSpace(upload) != "" && len(selected) == 0 {
		return c, errors.New("当前消息无此附件")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	c, err = r.P.Challenge(a["challenge_id"])
	if err != nil {
		return c, err
	}
	version := a["expected_version"]
	if version != "" && version != strconv.Itoa(c.Version) {
		return c, fmt.Errorf("题目已更新到版本 %d，请重新核对", c.Version)
	}
	platform := r.platformChallenge(c)
	if platform {
		in, _, err := r.P.AddSupplement(c.ID, project.SupplementInput{
			Description: text, Hints: nonEmptyHint(hint), Files: uploadFileRefs(selected),
		})
		if err != nil {
			return c, err
		}
		if err = checkManifest(in); err != nil {
			return c, err
		}
		c, _, err = r.P.Import(in)
		if err != nil {
			return c, err
		}
		return c, r.intake(c)
	}
	in, err := r.P.Input(c.ID)
	if err != nil {
		return c, err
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
	for _, f := range selected {
		image := f.Image()
		sum := f.SHA256
		replace := -1
		for i := range in.Files {
			if !strings.EqualFold(in.Files[i].Name, f.Name) {
				continue
			}
			if in.Files[i].Image != image && version == "" {
				return c, fmt.Errorf("同名文件 %q 的类型发生变化，确认替换时请指定 expected_version", f.Name)
			}
			if in.Files[i].SHA256 == sum && in.Files[i].Image == image {
				replace = -2
				break
			}
			if version == "" {
				return c, fmt.Errorf("已有同名文件 %q，确认替换时请指定 expected_version", f.Name)
			}
			replace = i
			break
		}
		switch {
		case replace == -2:
			continue
		case replace >= 0:
			in.Files = slices.Delete(in.Files, replace, replace+1)
		}
		in.Files = append(in.Files, project.FileRef{
			Name: f.Name, Size: f.Size, SHA256: sum, Image: image, Path: f.Path,
		})
	}
	c, _, err = r.P.Import(in)
	if err != nil {
		return c, err
	}
	return c, r.intake(c)
}

func nonEmptyHint(hint string) []string {
	if strings.TrimSpace(hint) == "" {
		return nil
	}
	return []string{hint}
}
