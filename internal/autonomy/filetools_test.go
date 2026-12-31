package autonomy

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func autonomyTestTools(t *testing.T) (map[string]tool.CoreTool, map[string]string) {
	t.Helper()
	root := t.TempDir()
	dirs := map[string]string{
		"work":   filepath.Join(root, "work"),
		"source": filepath.Join(root, "source"),
		"shared": filepath.Join(root, "shared"),
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	all := autonomyFileTools(dirs["work"], dirs["source"], dirs["shared"], settings.Tools{ReadMax: 64, WriteMax: 32})
	byName := make(map[string]tool.CoreTool, len(all))
	for _, item := range all {
		byName[item.Name()] = item
	}
	return byName, dirs
}

func callAutonomyFileTool(t *testing.T, item tool.CoreTool, args any, workDir string) tool.Result {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	result, err := item.Call(context.Background(), raw, &tool.ToolContext{WorkingDir: workDir})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestAutonomyFileToolsWriteReadAndList(t *testing.T) {
	tools, dirs := autonomyTestTools(t)
	result := callAutonomyFileTool(t, tools["write_file"], map[string]any{
		"path": "sub/data.txt",
		"text": "one\ntwo\nthree\n",
	}, dirs["work"])
	if result.IsError {
		t.Fatal(result.Flatten())
	}
	result = callAutonomyFileTool(t, tools["read_file"], map[string]any{
		"path": "sub/data.txt", "offset": 2, "limit": 1,
	}, dirs["work"])
	if result.IsError {
		t.Fatal(result.Flatten())
	}
	var page map[string]any
	if err := json.Unmarshal([]byte(result.Flatten()), &page); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(page["text"].(string)); got != "two" {
		t.Fatalf("text = %q", got)
	}

	result = callAutonomyFileTool(t, tools["list_files"], map[string]any{"path": "sub"}, dirs["work"])
	if result.IsError {
		t.Fatal(result.Flatten())
	}
	var listed struct {
		Entries []string `json:"entries"`
	}
	if err := json.Unmarshal([]byte(result.Flatten()), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Entries) != 1 || listed.Entries[0] != "data.txt" {
		t.Fatalf("entries = %#v", listed.Entries)
	}
}

func TestAutonomyFileToolsEnforceAreaAndSizeLimits(t *testing.T) {
	tools, dirs := autonomyTestTools(t)
	if err := os.WriteFile(filepath.Join(dirs["source"], "source.txt"), []byte("source"), 0600); err != nil {
		t.Fatal(err)
	}
	result := callAutonomyFileTool(t, tools["read_file"], map[string]any{
		"area": "source", "path": "source.txt",
	}, dirs["work"])
	if result.IsError || !strings.Contains(result.Flatten(), "source") {
		t.Fatalf("source read failed: %s", result.Flatten())
	}
	result = callAutonomyFileTool(t, tools["write_file"], map[string]any{
		"path": "large.txt", "text": strings.Repeat("x", 33),
	}, dirs["work"])
	if !result.IsError || !strings.Contains(result.Flatten(), "write limit") {
		t.Fatalf("oversized write was not rejected: %s", result.Flatten())
	}
	for _, path := range []string{"../escape.txt", "/tmp/escape.txt", "a/../../escape.txt"} {
		result = callAutonomyFileTool(t, tools["write_file"], map[string]any{"path": path, "text": "x"}, dirs["work"])
		if !result.IsError {
			t.Fatalf("path %q was accepted", path)
		}
	}
}

func TestAutonomyFileReadBase64AndBinaryPreview(t *testing.T) {
	tools, dirs := autonomyTestTools(t)
	path := filepath.Join(dirs["work"], "binary.bin")
	if err := os.WriteFile(path, []byte{0, 1, 2, 3, 4}, 0600); err != nil {
		t.Fatal(err)
	}
	result := callAutonomyFileTool(t, tools["read_file"], map[string]any{"path": "binary.bin"}, dirs["work"])
	if result.IsError || !strings.Contains(result.Flatten(), `"format":"binary"`) {
		t.Fatalf("binary preview = %s", result.Flatten())
	}
	result = callAutonomyFileTool(t, tools["read_file"], map[string]any{
		"path": "binary.bin", "format": "base64", "limit": 3,
	}, dirs["work"])
	if result.IsError || !strings.Contains(result.Flatten(), `"base64":"AAEC"`) {
		t.Fatalf("base64 read = %s", result.Flatten())
	}
}

func TestAutonomyFileToolsMetadata(t *testing.T) {
	tools, _ := autonomyTestTools(t)
	for _, name := range []string{"list_files", "read_file"} {
		if !tools[name].IsReadOnly(nil) || !tools[name].IsConcurrencySafe(nil) {
			t.Fatalf("%s must be a concurrent read", name)
		}
	}
	if tools["write_file"].IsReadOnly(nil) || tools["write_file"].IsConcurrencySafe(nil) {
		t.Fatal("write_file must be exclusive and mutating")
	}
}

func TestAutonomyFileRelRejectsEscape(t *testing.T) {
	for _, value := range []string{"../secret", "/absolute", "a/../../secret", "..\x00bad"} {
		if _, err := autonomyFileRel(value, ""); err == nil {
			t.Fatalf("path %q was accepted", value)
		}
	}
	got, err := autonomyFileRel("dir/file", "")
	if err != nil || got != filepath.Clean("dir/file") {
		t.Fatalf("valid relative path: %q, %v", got, err)
	}
}
