package project

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPublishWriteupCopiesReferencedScreenshots(t *testing.T) {
	p, err := Create(t.TempDir(), "writeup-images", "manual")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	c, _, err := p.Import(Input{Name: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	s, err := p.NewSession(c.ID, "", "solver")
	if err != nil {
		t.Fatal(err)
	}
	f, _, err := p.ReportFlag(s.ID, "flag{fixture}")
	if err != nil {
		t.Fatal(err)
	}
	w, err := p.NewWriteup(f.ID)
	if err != nil {
		t.Fatal(err)
	}
	shots := filepath.Join(w.WorkDir, "screenshots")
	if err = os.Mkdir(shots, 0700); err != nil {
		t.Fatal(err)
	}
	image := []byte("\x89PNG\r\n\x1a\nfixture screenshot")
	if err = os.WriteFile(filepath.Join(shots, "flag-shot.png"), image, 0600); err != nil {
		t.Fatal(err)
	}
	if err = p.PublishWriteup(w.ID, "前文\n\n![出 flag](screenshots/flag-shot.png)\n"); err != nil {
		t.Fatal(err)
	}
	report, err := p.CurrentWriteup(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "](writeup-assets/") || !strings.Contains(string(body), "/flag-shot.png)") {
		t.Fatalf("screenshot reference was not rewritten: %s", body)
	}
	files, err := filepath.Glob(filepath.Join(c.Dir, "writeup-assets", "*", "flag-shot.png"))
	if err != nil || len(files) != 1 {
		t.Fatalf("published screenshots=%v err=%v", files, err)
	}
	copied, err := os.ReadFile(files[0])
	if err != nil || !bytes.Equal(copied, image) {
		t.Fatalf("published screenshot changed: %q err=%v", copied, err)
	}
	if err = p.PublishWriteup(w.ID, "![missing](screenshots/missing.png)"); err == nil {
		t.Fatal("missing screenshot was published")
	}
	body, err = os.ReadFile(report)
	if err != nil || !strings.Contains(string(body), "/flag-shot.png)") {
		t.Fatalf("failed revision replaced the current report: %s err=%v", body, err)
	}
}
