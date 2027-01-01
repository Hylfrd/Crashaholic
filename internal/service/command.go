package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/project"
)

type Command struct {
	Op          string   `json:"op"`
	Name        string   `json:"name"`
	Description *string  `json:"description"`
	Category    string   `json:"category"`
	ExternalID  string   `json:"external_id"`
	Challenge   string   `json:"challenge"`
	Session     string   `json:"session"`
	Message     string   `json:"message"`
	Files       []string `json:"files"`
	Images      []string `json:"images"`
	Hints       []string `json:"hints"`
	Role        string   `json:"role"`
	Start       string   `json:"start"`
	End         string   `json:"end"`
	Server      string   `json:"server"`
	Writeups    *bool    `json:"writeups"`
	Flag        string   `json:"flag_id"`
	Status      string   `json:"status"`
	After       int64    `json:"after"`
}

func hasStreamingUpload(q Request) bool {
	if q.Action == "send" && len(q.Uploads) > 0 {
		return true
	}
	return q.Action == "command" && (q.Command.Op == "message" || q.Command.Op == "import") &&
		len(q.Command.Files)+len(q.Command.Images) > 0
}

func (c Command) importInput(r projectRuntime) (project.Input, error) {
	p := r.Project()
	in := project.Input{Name: c.Name, Source: "manual", ExternalID: c.ExternalID}
	var existing *project.Input
	if c.Challenge != "" {
		var err error
		in, err = p.Input(c.Challenge)
		if err != nil {
			return in, err
		}
		copy := in
		existing = &copy
		if c.Name != "" {
			in.Name = c.Name
		}
	}
	if c.Category != "" {
		in.Category = c.Category
	}
	if c.Description != nil {
		in.Description = *c.Description
	}
	in.Hints = append(in.Hints, c.Hints...)
	files, err := c.readUploads()
	if err != nil {
		return in, err
	}
	for _, file := range files {
		filtered := in.Files[:0]
		for _, existing := range in.Files {
			if !strings.EqualFold(existing.Name, file.Name) {
				filtered = append(filtered, existing)
			}
		}
		in.Files = filtered
		in.Files = append(in.Files, project.FileRef{
			Name: file.Name, Size: file.Size, SHA256: file.SHA256,
			Image: file.IsImage, Path: file.Path,
		})
	}
	return in, r.PrepareImport(in, existing)
}

// CLI paths refer to the client's filesystem view and must be absolute
// before the command reaches the service in its own working directory.
func (c Command) readUploads() ([]project.Upload, error) {
	var uploads []project.Upload
	seen := map[string]bool{}
	for group, paths := range [][]string{c.Files, c.Images} {
		for _, name := range paths {
			if !filepath.IsAbs(name) {
				return nil, errors.New("附件路径必须是绝对路径")
			}
			base := filepath.Base(name)
			if seen[strings.ToLower(base)] {
				return nil, errors.New("duplicate file name: " + base)
			}
			seen[strings.ToLower(base)] = true
			st, err := os.Lstat(name)
			if err != nil {
				return nil, err
			}
			if !st.Mode().IsRegular() {
				return nil, errors.New("附件必须是普通文件")
			}
			uploads = append(uploads, project.Upload{
				Name: base, Path: name, Size: st.Size(), IsImage: group == 1,
			})
		}
	}
	return uploads, nil
}
func handle(ctx context.Context, r projectRuntime, c Command) (any, error) {
	switch c.Op {
	case "status":
		return r.Status()
	case "events":
		return r.Project().Events(c.After)
	case "inbox":
		return r.Inbox(c.After)
	case "sessions":
		return r.Project().Sessions(c.Challenge)
	case "import":
		in, err := c.importInput(r)
		if err != nil {
			return nil, err
		}
		v, changed, err := r.Import(in)
		return map[string]any{"challenge": v, "changed": changed}, err
	case "message":
		files, err := c.readUploads()
		if err != nil {
			return nil, err
		}
		return r.SendFiles(c.Session, c.Message, files)
	case "delegate":
		return r.Delegate(c.Session, c.Role, c.Message)
	case "stop":
		return true, r.Stop(c.Session)
	case "refresh":
		return r.Refresh(c.Session)
	case "pause", "resume":
		if c.Challenge != "" {
			return true, r.ControlChallenge(c.Challenge, c.Op, c.Message)
		}
		return true, r.PauseFromUI(c.Op == "pause")
	case "cancel":
		return true, r.ControlChallenge(c.Challenge, "cancel", c.Message)
	case "configure":
		return true, r.Configure(c.Server, c.Start, c.End, c.Writeups)
	case "discover":
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		return r.Discover(ctx)
	case "confirm":
		status := strings.ToUpper(c.Status)
		manual, ok := r.(manualRuntime)
		if !ok {
			return nil, errors.New("当前项目不支持人工判定")
		}
		return true, manual.ConfirmFlag(c.Flag, status)
	case "history":
		id := c.Session
		if id == "" || id == "main" {
			id = r.Project().Info.MainID
		}
		return r.Project().TurnHistory(ctx, id, c.After)
	default:
		return nil, fmt.Errorf("unknown operation %q", c.Op)
	}
}
