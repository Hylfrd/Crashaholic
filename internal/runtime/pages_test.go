package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func pageFixture(t *testing.T, content string) *os.File {
	t.Helper()
	name := filepath.Join(t.TempDir(), "材料.txt")
	if err := os.WriteFile(name, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func TestLongTextContinuation(t *testing.T) {
	// Split before a 4-byte rune, then fit many HTML escapes into multiple
	// JSON-limited pages. Concatenating unnumbered fragments must be lossless.
	body := "一😀" + strings.Repeat("<&>界", 5000) + "尾"
	f := pageFixture(t, "first\n"+body+"\nlast")
	a := args{"offset": "2", "limit": "1"}
	var got strings.Builder
	var max int64 = 5
	for i := 0; i < 20; i++ {
		page, err := readPage(f, a, max)
		if err != nil {
			t.Fatal(err)
		}
		p := page.(map[string]any)
		data, err := json.Marshal(p)
		if err != nil || len(data) >= 30000 {
			t.Fatal("SDK would truncate page")
		}
		part := p["text"].(string)
		if !strings.HasPrefix(part, "L2: ") {
			t.Fatal("lost original line number")
		}
		got.WriteString(strings.TrimPrefix(part, "L2: "))
		if p["next_offset"] == int64(3) {
			break
		}
		a = args{"byte_offset": strconv.FormatInt(p["next_byte_offset"].(int64), 10), "limit": "1"}
		max = 65536
	}
	if got.String() != body+"\n" {
		t.Fatal("page boundary lost or repeated data")
	}
}

func TestBinaryPage(t *testing.T) {
	f := pageFixture(t, "\x00\xff"+strings.Repeat("a", 50000))
	v, err := readPage(f, args{}, 65536)
	if err != nil {
		t.Fatal(err)
	}
	p := v.(map[string]any)
	if p["format"] != "binary" || len(p["preview_hex"].(string)) > 64 || p["base64"] != nil {
		t.Fatal("binary is not bounded")
	}
	v, err = readPage(f, args{"format": "base64", "byte_offset": "1", "limit": "2"}, 65536)
	if err != nil {
		t.Fatal(err)
	}
	p = v.(map[string]any)
	if p["base64"] != "/2E=" || p["next_byte_offset"] != int64(3) {
		t.Fatal(p)
	}
}

func TestDirectoryPage(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"b", ".hidden", "a", "文档"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	v, err := listPage(f, args{"offset": "2", "limit": "1"})
	if err != nil {
		t.Fatal(err)
	}
	p := v.(map[string]any)
	if p["next_offset"] != int64(3) || strings.Join(p["entries"].([]string), ",") != "b" {
		t.Fatal(p)
	}
}
