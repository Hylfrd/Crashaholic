package project

import (
	"archive/zip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHistoryFlagActionsComeFromStructuredRecords(t *testing.T) {
	p, err := Create(t.TempDir(), "history-actions", "manual")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if _, err = p.DB.Exec(`CREATE TABLE tool_activity(
 id INTEGER PRIMARY KEY, turn_id INTEGER NOT NULL, name TEXT NOT NULL, status TEXT NOT NULL,
 started_ms INTEGER NOT NULL, ended_ms INTEGER NOT NULL DEFAULT 0);
CREATE TABLE tool_io(activity_id INTEGER PRIMARY KEY, instruction TEXT NOT NULL DEFAULT '', result TEXT NOT NULL DEFAULT '');
CREATE TABLE turns(
 id INTEGER PRIMARY KEY, session_id TEXT NOT NULL, message TEXT NOT NULL,
 status TEXT NOT NULL DEFAULT 'queued', result TEXT NOT NULL DEFAULT '', queued_ms INTEGER NOT NULL,
 started_ms INTEGER, finished_ms INTEGER, request_key TEXT UNIQUE);`); err != nil {
		t.Fatal(err)
	}
	c, _, err := p.Import(Input{Name: "action fixture", Description: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	session, err := p.NewSession(c.ID, "", "solver")
	if err != nil {
		t.Fatal(err)
	}
	const value = "DASCTF{structured-only}"
	flag, _, err := p.ReportFlag(session.ID, value)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := p.RecentHistory(p.Info.MainID, "Main", 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range rows {
		if row.EventKind != "flag_found" {
			continue
		}
		found = true
		if row.ActionKind != ActionCopyFlag || row.ActionTargetID != flag.ID || row.ActionCopy != value {
			t.Fatalf("flag_found action = %+v", row)
		}
	}
	if !found {
		t.Fatalf("flag_found not returned: %+v", rows)
	}
	for _, status := range []string{"DELIVERED", "SUBMITTING", "ACCEPTED"} {
		if err = p.SetFlagStatus(flag.ID, status, "fixture"); err != nil {
			t.Fatal(err)
		}
	}
	rows, err = p.RecentHistory(p.Info.MainID, "Main", 0)
	if err != nil {
		t.Fatal(err)
	}
	accepted := false
	for _, row := range rows {
		if row.EventKind == "flag_accepted" {
			accepted = true
			if row.ActionKind != ActionCopyFlag || row.ActionTargetID != flag.ID || row.ActionCopy != value {
				t.Fatalf("flag_accepted action = %+v", row)
			}
		}
	}
	if !accepted {
		t.Fatalf("flag_accepted not returned: %+v", rows)
	}
	// A plain model reply containing the exact same bytes is not a flag report.
	now := time.Now().UnixMilli()
	if _, err = p.DB.Exec(`INSERT INTO turns(session_id,message,status,result,queued_ms,started_ms,finished_ms)
 VALUES(?,?, 'completed', ?, ?, ?, ?)`, p.Info.MainID, value+" is text in a prompt", value, now, now, now); err != nil {
		t.Fatal(err)
	}
	rows, err = p.RecentHistory(p.Info.MainID, "Main", 0)
	if err != nil {
		t.Fatal(err)
	}
	plain := false
	for _, row := range rows {
		if row.Position == 1 && strings.Contains(row.Text, value) {
			plain = true
			if row.ActionKind != "" || row.ActionTargetID != "" || row.ActionCopy != "" {
				t.Fatalf("plain text received a flag action: %+v", row)
			}
		}
	}
	if !plain {
		t.Fatalf("plain message missing from history: %+v", rows)
	}
}

func TestWriteupArchiveAndArtifactDownload(t *testing.T) {
	p, err := Create(t.TempDir(), "archive-actions", "manual")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	c, _, err := p.Import(Input{Name: "zip fixture", Description: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	member, err := p.NewSession(c.ID, "", "solver")
	if err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(member.WorkDir, "result.bin")
	if err = os.WriteFile(work, []byte("shared payload"), 0600); err != nil {
		t.Fatal(err)
	}
	_, artifactID, err := p.PublishWithID(member.ID, "result.bin")
	if err != nil {
		t.Fatal(err)
	}
	download, err := p.ResolveArtifactDownload(artifactID)
	if err != nil {
		t.Fatal(err)
	}
	if download.Filename != "result.bin" || download.Size != int64(len("shared payload")) {
		t.Fatalf("shared artifact = %+v", download)
	}

	flag, _, err := p.ReportFlag(member.ID, "flag{archive}")
	if err != nil {
		t.Fatal(err)
	}
	writer, err := p.NewWriteup(flag.ID)
	if err != nil {
		t.Fatal(err)
	}
	shots := filepath.Join(writer.WorkDir, "screenshots")
	if err = os.Mkdir(shots, 0700); err != nil {
		t.Fatal(err)
	}
	image := []byte("\x89PNG\r\n\x1a\nfixture")
	if err = os.WriteFile(filepath.Join(shots, "flag.png"), image, 0600); err != nil {
		t.Fatal(err)
	}
	if err = p.PublishWriteup(writer.ID, "# report\n\n![flag](screenshots/flag.png)\n"); err != nil {
		t.Fatal(err)
	}
	var publication, zipID, zipRel string
	if err = p.DB.QueryRow(`SELECT id FROM artifacts WHERE session_id=? AND path='writeup.md' ORDER BY rowid DESC LIMIT 1`, writer.ID).Scan(&publication); err != nil {
		t.Fatal(err)
	}
	zipRel = writeupArchiveName(publication)
	if err = p.DB.QueryRow(`SELECT id FROM artifacts WHERE session_id=? AND path=?`, writer.ID, zipRel).Scan(&zipID); err != nil {
		t.Fatal(err)
	}
	download, err = p.ResolveArtifactDownload(zipID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(download.Filename, "-writeup.zip") {
		t.Fatalf("zip download filename = %q", download.Filename)
	}
	reader, err := zip.OpenReader(download.Path)
	if err != nil {
		t.Fatal(err)
	}
	entries := map[string]string{}
	for _, entry := range reader.File {
		rc, openErr := entry.Open()
		if openErr != nil {
			t.Fatal(openErr)
		}
		data, readErr := io.ReadAll(rc)
		_ = rc.Close()
		if readErr != nil {
			t.Fatal(readErr)
		}
		entries[entry.Name] = string(data)
	}
	_ = reader.Close()
	if !strings.Contains(entries["writeup.md"], "writeup-assets/"+publication+"/flag.png") {
		t.Fatalf("writeup.md entry = %q", entries["writeup.md"])
	}
	if entries["writeup-assets/"+publication+"/flag.png"] != string(image) {
		t.Fatalf("archive asset mismatch")
	}
	asset, err := p.ResolveArtifactPath(writer.ID, "writeup-assets/"+publication+"/flag.png")
	if err != nil || asset.Size != int64(len(image)) || !strings.HasSuffix(asset.Filename, "flag.png") {
		t.Fatalf("writeup asset path download = %+v err=%v", asset, err)
	}
	if _, err = p.ResolveArtifactPath(writer.ID, "writeup-assets/"+publication+"/../writeup.md"); err == nil {
		t.Fatal("writeup asset traversal was accepted")
	}
	// Simulate a report published before archive support existed: the
	// archive must be rebuilt on demand from the current publication.
	if err = os.Remove(download.Path); err != nil {
		t.Fatal(err)
	}
	if _, err = p.DB.Exec("DELETE FROM artifacts WHERE id=?", zipID); err != nil {
		t.Fatal(err)
	}
	rebuilt, err := p.EnsureWriteupArchive(writer.ID)
	if err != nil || rebuilt == "" || rebuilt == zipID {
		t.Fatalf("legacy archive rebuild = %q err=%v", rebuilt, err)
	}
	if _, err = p.ResolveArtifactDownload(rebuilt); err != nil {
		t.Fatalf("rebuilt archive is not downloadable: %v", err)
	}
	zipID = rebuilt
	if err = p.PublishWriteup(writer.ID, "# second report"); err != nil {
		t.Fatal(err)
	}
	if _, err = p.ResolveArtifactDownload(zipID); err == nil {
		t.Fatal("old ZIP remained downloadable after republish")
	}
	if _, err = p.ResolveArtifactPath(writer.ID, "writeup-assets/"+publication+"/flag.png"); err == nil {
		t.Fatal("old writeup asset remained downloadable after republish")
	}
	if _, err = p.ResolveArtifactDownload(artifactID); err != nil {
		t.Fatalf("current shared artifact invalidated by unrelated writeup republish: %v", err)
	}
}

func TestResolveArtifactRejectsStaleVersionAndTraversal(t *testing.T) {
	p, err := Create(t.TempDir(), "artifact-safety", "manual")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	c, _, err := p.Import(Input{Name: "safe fixture", Description: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	member, err := p.NewSession(c.ID, "", "solver")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(member.WorkDir, "note.txt"), []byte("note"), 0600); err != nil {
		t.Fatal(err)
	}
	_, artifactID, err := p.PublishWithID(member.ID, "note.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.ResolveArtifactDownload(artifactID); err != nil {
		t.Fatalf("current artifact failed before version bump: %v", err)
	}
	c2, _, err := p.Import(Input{ID: c.ID, Name: c.Name, Description: "v2"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.ResolveArtifactDownload(artifactID); err == nil {
		t.Fatal("stale artifact remained downloadable")
	}
	if _, err = p.DB.Exec(`INSERT INTO artifacts VALUES('bad-path',?,?,?,'../note.txt')`, member.ID, c2.ID, c2.Version); err != nil {
		t.Fatal(err)
	}
	if _, err = p.ResolveArtifactDownload("bad-path"); err == nil {
		t.Fatal("path traversal artifact was downloadable")
	}
}
