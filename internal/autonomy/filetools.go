package autonomy

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

const autonomyFilePageBytes = 28000

type autonomyFileListArgs struct {
	Area   string `json:"area,omitempty"`
	Path   string `json:"path,omitempty"`
	Offset int    `json:"offset,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

type autonomyFileReadArgs struct {
	Area       string `json:"area,omitempty"`
	Path       string `json:"path"`
	Offset     int    `json:"offset,omitempty"`
	Limit      int    `json:"limit,omitempty"`
	ByteOffset *int   `json:"byte_offset,omitempty"`
	Format     string `json:"format,omitempty"`
}

type autonomyFileWriteArgs struct {
	Path string `json:"path"`
	Text string `json:"text"`
}

// autonomyFileTools is intentionally private to the autonomous workflow. It
// shares only Norma's CoreTool contract; it does not depend on the interactive
// project/session implementation or its artifact state machine.
func autonomyFileTools(workDir, sourceDir, sharedDir string, limits settings.Tools) []tool.CoreTool {
	return []tool.CoreTool{
		autonomyFileSpec("list_files",
			"List a bounded page of filenames below the selected area root. area defaults to work; path is relative to that root and defaults to '.'.",
			map[string]any{
				"type": "object",
				"properties": map[string]any{
					"area":   map[string]any{"type": "string", "enum": []string{"work", "source", "shared"}},
					"path":   map[string]any{"type": "string"},
					"offset": map[string]any{"type": "integer", "minimum": 1},
					"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": 512},
				},
				"additionalProperties": false,
			}, true, func(ctx context.Context, raw json.RawMessage) (any, error) {
				var in autonomyFileListArgs
				if err := decodeAutonomyFileArgs(raw, &in); err != nil {
					return nil, err
				}
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				area, rootPath, err := autonomyFileArea(in.Area, workDir, sourceDir, sharedDir)
				if err != nil {
					return nil, err
				}
				rel, err := autonomyFileRel(in.Path, ".")
				if err != nil {
					return nil, err
				}
				root, err := os.OpenRoot(rootPath)
				if err != nil {
					return nil, fmt.Errorf("open %s area: %w", area, err)
				}
				defer root.Close()
				f, err := root.Open(rel)
				if err != nil {
					return nil, err
				}
				defer f.Close()
				info, err := f.Stat()
				if err != nil {
					return nil, err
				}
				if !info.IsDir() {
					return nil, errors.New("list_files path is not a directory")
				}
				names, err := f.Readdirnames(-1)
				if err != nil {
					return nil, err
				}
				visible := names[:0]
				for _, name := range names {
					if filepath.IsLocal(name) && name != "." && name != ".." {
						visible = append(visible, name)
					}
				}
				sort.Strings(visible)
				offset, limit := in.Offset, in.Limit
				if offset == 0 {
					offset = 1
				}
				if limit == 0 {
					limit = 200
				}
				if offset < 1 || offset > len(visible)+1 {
					return nil, fmt.Errorf("offset must be in 1..%d", len(visible)+1)
				}
				if limit < 1 || limit > 512 {
					return nil, errors.New("limit must be in 1..512")
				}
				entries := []string{}
				budget := autonomyFilePageBytes
				for _, name := range visible[offset-1:] {
					encoded, _ := json.Marshal(name)
					if len(entries) >= limit || budget-len(encoded)-1 < 0 {
						break
					}
					entries = append(entries, name)
					budget -= len(encoded) + 1
				}
				next := offset + len(entries)
				out := map[string]any{"area": area, "path": rel, "entries": entries, "offset": offset, "truncated": next <= len(visible)}
				if next <= len(visible) {
					out["next_offset"] = next
				}
				return out, nil
			}),
		autonomyFileSpec("read_file",
			"Read a bounded page from a regular file. area defaults to work. Text may be paged by starting line (offset) or exact byte position (byte_offset); base64 mode returns exact bytes.",
			map[string]any{
				"type": "object",
				"properties": map[string]any{
					"area":        map[string]any{"type": "string", "enum": []string{"work", "source", "shared"}},
					"path":        map[string]any{"type": "string"},
					"offset":      map[string]any{"type": "integer", "minimum": 1},
					"limit":       map[string]any{"type": "integer", "minimum": 1, "maximum": 2000},
					"byte_offset": map[string]any{"type": "integer", "minimum": 0},
					"format":      map[string]any{"type": "string", "enum": []string{"auto", "text", "base64"}},
				},
				"required":             []string{"path"},
				"additionalProperties": false,
			}, true, func(ctx context.Context, raw json.RawMessage) (any, error) {
				var in autonomyFileReadArgs
				if err := decodeAutonomyFileArgs(raw, &in); err != nil {
					return nil, err
				}
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				area, rootPath, err := autonomyFileArea(in.Area, workDir, sourceDir, sharedDir)
				if err != nil {
					return nil, err
				}
				rel, err := autonomyFileRel(in.Path, "")
				if err != nil {
					return nil, err
				}
				root, err := os.OpenRoot(rootPath)
				if err != nil {
					return nil, fmt.Errorf("open %s area: %w", area, err)
				}
				defer root.Close()
				f, err := root.Open(rel)
				if err != nil {
					return nil, err
				}
				defer f.Close()
				out, err := autonomyReadFilePage(ctx, f, in, limits.ReadMax)
				if err != nil {
					return nil, err
				}
				out["area"] = area
				out["path"] = rel
				return out, nil
			}),
		autonomyFileSpec("write_file",
			"Create or replace a text file inside your private work area. source and shared are never writable.",
			map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{"type": "string"},
					"text": map[string]any{"type": "string"},
				},
				"required":             []string{"path", "text"},
				"additionalProperties": false,
			}, false, func(ctx context.Context, raw json.RawMessage) (any, error) {
				var in autonomyFileWriteArgs
				if err := decodeAutonomyFileArgs(raw, &in); err != nil {
					return nil, err
				}
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				rel, err := autonomyFileRel(in.Path, "")
				if err != nil {
					return nil, err
				}
				limit := limits.WriteMax
				if limit <= 0 || limit > 16<<20 {
					limit = 1 << 20
				}
				if int64(len(in.Text)) > limit {
					return nil, fmt.Errorf("text exceeds %d byte write limit", limit)
				}
				root, err := os.OpenRoot(workDir)
				if err != nil {
					return nil, err
				}
				defer root.Close()
				if dir := filepath.Dir(rel); dir != "." {
					if err = root.MkdirAll(dir, 0700); err != nil {
						return nil, err
					}
				}
				if err = root.WriteFile(rel, []byte(in.Text), 0600); err != nil {
					return nil, err
				}
				return map[string]any{"area": "work", "path": rel, "bytes": len(in.Text)}, nil
			}),
	}
}

func autonomyFileSpec(name, description string, schema map[string]any, readOnly bool, run func(context.Context, json.RawMessage) (any, error)) tool.CoreTool {
	return tool.Build(tool.Spec{
		Name:        name,
		Description: description,
		Schema:      schema,
		ReadOnly:    func(json.RawMessage) bool { return readOnly },
		Concurrent:  func(json.RawMessage) bool { return readOnly },
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.Allowed()
		},
		Run: func(ctx context.Context, raw json.RawMessage, _ *tool.ToolContext) (tool.Result, error) {
			out, err := run(ctx, raw)
			if err != nil {
				return tool.Errorf(err.Error()), nil
			}
			data, err := json.Marshal(out)
			if err != nil {
				return tool.Result{}, err
			}
			return tool.Text(string(data)), nil
		},
	})
}

func decodeAutonomyFileArgs(raw json.RawMessage, dst any) error {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("invalid trailing arguments")
	}
	return nil
}

func autonomyFileArea(area, workDir, sourceDir, sharedDir string) (string, string, error) {
	if area == "" {
		area = "work"
	}
	dirs := map[string]string{"work": workDir, "source": sourceDir, "shared": sharedDir}
	dir, ok := dirs[area]
	if !ok {
		return "", "", errors.New("area must be work, source, or shared")
	}
	if strings.TrimSpace(dir) == "" {
		return "", "", fmt.Errorf("%s area is not configured", area)
	}
	return area, dir, nil
}

func autonomyFileRel(raw, fallback string) (string, error) {
	if raw == "" {
		raw = fallback
	}
	if raw == "" || strings.ContainsRune(raw, 0) || filepath.IsAbs(raw) || !filepath.IsLocal(raw) {
		return "", errors.New("path must be relative and remain inside the selected area")
	}
	clean := filepath.Clean(raw)
	if clean == "." && fallback == "" {
		return "", errors.New("expected a file path")
	}
	return clean, nil
}

func autonomyReadFilePage(ctx context.Context, f *os.File, in autonomyFileReadArgs, readMax int64) (map[string]any, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New("expected a regular file")
	}
	if readMax <= 0 || readMax > 16<<20 {
		readMax = 65536
	}
	size := st.Size()
	format := in.Format
	if format == "" {
		format = "auto"
	}
	if format != "auto" && format != "text" && format != "base64" {
		return nil, errors.New("format must be auto, text, or base64")
	}
	limit := in.Limit
	if limit == 0 {
		if format == "base64" {
			limit = 2000
		} else {
			limit = 200
		}
	}
	if limit < 1 || limit > 2000 {
		return nil, errors.New("limit must be in 1..2000")
	}
	if in.Offset == 0 && in.ByteOffset == nil && format != "base64" {
		in.Offset = 1
	}
	if in.Offset > 0 && in.ByteOffset != nil {
		return nil, errors.New("use either line offset or byte_offset")
	}
	if format == "base64" && in.Offset > 0 {
		return nil, errors.New("base64 reads use byte_offset and limit in bytes")
	}
	start := int64(0)
	if in.ByteOffset != nil {
		start = int64(*in.ByteOffset)
	}
	if start < 0 || start > size {
		return nil, errors.New("byte_offset is beyond end of file")
	}
	if in.Offset > 0 {
		start, err = autonomyLinePosition(ctx, f, in.Offset)
		if err != nil {
			return nil, err
		}
	}
	byteBudget := min(readMax, int64(autonomyFilePageBytes))
	if format == "base64" {
		if int64(limit) < byteBudget {
			byteBudget = int64(limit)
		}
	}
	data := make([]byte, byteBudget)
	n, readErr := f.ReadAt(data, start)
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return nil, readErr
	}
	data = data[:n]
	if format == "base64" {
		end := start + int64(len(data))
		out := map[string]any{"format": "base64", "base64": base64.StdEncoding.EncodeToString(data),
			"byte_offset": start, "size": size, "truncated": end < size}
		if end < size {
			out["next_byte_offset"] = end
		}
		return out, nil
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		if format == "text" {
			return nil, errors.New("file is not UTF-8 text; use format=base64")
		}
		preview := data
		if len(preview) > 32 {
			preview = preview[:32]
		}
		end := start + int64(len(preview))
		out := map[string]any{"format": "binary", "preview_hex": hex.EncodeToString(preview),
			"byte_offset": start, "size": size, "truncated": end < size,
			"hint": "use format=base64 and byte_offset for exact bytes"}
		if end < size {
			out["next_byte_offset"] = end
		}
		return out, nil
	}
	lineCount := 0
	endOffset := len(data)
	for i, b := range data {
		if b == '\n' {
			lineCount++
			if lineCount >= limit {
				endOffset = i + 1
				break
			}
		}
	}
	if endOffset < len(data) {
		data = data[:endOffset]
	} else if len(data) > 0 && data[len(data)-1] != '\n' {
		lineCount++
	}
	end := start + int64(len(data))
	out := map[string]any{
		"format": "text", "text": string(data), "size": size,
		"line_offset": in.Offset, "byte_offset": start, "lines_read": lineCount,
		"truncated": end < size,
	}
	if end < size {
		out["next_byte_offset"] = end
		out["next_offset"] = in.Offset + max(lineCount, 0)
	}
	return out, nil
}

func autonomyLinePosition(ctx context.Context, f *os.File, offset int) (int64, error) {
	if offset < 1 {
		return 0, errors.New("offset must be at least 1")
	}
	if offset == 1 {
		return 0, nil
	}
	buf := make([]byte, 32<<10)
	pos, line := int64(0), 1
	for pos < 1<<30 {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		n, err := f.ReadAt(buf, pos)
		for i := 0; i < n; i++ {
			pos++
			if buf[i] == '\n' {
				line++
				if line == offset {
					return pos, nil
				}
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return 0, err
		}
		if n == 0 {
			break
		}
	}
	return 0, errors.New("line offset is beyond end of file")
}
