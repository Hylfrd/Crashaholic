package project

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUploadPublishesOnlyCommittedBatches(t *testing.T) {
	p, err := Create(t.TempDir(), "streaming", "manual")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	main, err := p.Session(p.Info.MainID)
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "large.bin")
	const size = 1<<20 + 17
	if err := os.WriteFile(source, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(source, size); err != nil {
		t.Fatal(err)
	}
	batch, err := p.Stage(main, []Upload{{Name: "large.bin", Path: source, Size: size}})
	if err != nil {
		t.Fatal(err)
	}
	files, err := p.Uploads(main, batch)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Size != size || files[0].Data != nil || files[0].Path == "" {
		t.Fatalf("unexpected streamed batch: %+v", files)
	}
	p.MarkUploadConsumed(batch)
	// An interrupted upload may have left a UUID directory with no commit.
	const interrupted = "8405a8f2-f41f-48cb-9a63-82bf296899d0"
	orphan := filepath.Join(p.Dir, ".incoming", interrupted)
	if err := os.Mkdir(orphan, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphan, "unfinished.bin"), []byte("prefix"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Uploads(main, interrupted); err == nil {
		t.Fatal("uncommitted batch is readable")
	}
	again, err := p.Uploads(main, batch)
	if err != nil || len(again) != 1 || again[0].Path != files[0].Path {
		t.Fatalf("persistent upload_ref lost after consume: %+v err=%v", again, err)
	}
	listed, err := p.ListUploads(main)
	if err != nil || len(listed) != 1 || !listed[0].Consumed || listed[0].TotalBytes != size {
		t.Fatalf("listed batches=%+v err=%v", listed, err)
	}
	var refs []FileRef
	for _, f := range files {
		refs = append(refs, FileRef{Name: f.Name, Size: f.Size, SHA256: f.SHA256, Path: f.Path})
	}
	ch, _, err := p.Import(Input{Name: "streamed snapshot", Files: refs})
	if err != nil {
		t.Fatal(err)
	}
	in, err := p.Input(ch.ID)
	if err != nil || len(in.Files) != 1 || in.Files[0].Size != size || in.Files[0].SHA256 != files[0].SHA256 {
		t.Fatalf("snapshot input=%+v err=%v", in.Files, err)
	}
}

func TestPlatformSupplementsSurviveRefreshAndNeverOverwriteOriginals(t *testing.T) {
	p, err := Create(t.TempDir(), "supplements", "manual")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	base := Input{
		Source: "fixture", ExternalID: "A", Name: "platform", Description: "platform v1",
		Attachments: map[string][]byte{"base.txt": []byte("original")},
	}
	c, _, err := p.Import(base)
	if err != nil {
		t.Fatal(err)
	}
	main, err := p.Session(p.Info.MainID)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := p.Stage(main, []Upload{{Name: "base.txt", Data: []byte("local addition")}, {Name: "extra.txt", Data: []byte("extra")}})
	if err != nil {
		t.Fatal(err)
	}
	uploaded, err := p.Uploads(main, batch)
	if err != nil {
		t.Fatal(err)
	}
	var refs []FileRef
	for _, f := range uploaded {
		refs = append(refs, FileRef{Name: f.Name, Size: f.Size, SHA256: f.SHA256, Image: f.Image(), Path: f.Path})
	}
	in, _, err := p.AddSupplement(c.ID, SupplementInput{Description: "local note", Hints: []string{"hint"}, Files: refs})
	if err != nil {
		t.Fatal(err)
	}
	c, _, err = p.Import(in)
	if err != nil {
		t.Fatal(err)
	}
	first, err := p.Input(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Files) != 3 || len(first.Provenance) != 2 {
		t.Fatalf("supplement not merged: files=%+v provenance=%+v", first.Files, first.Provenance)
	}
	// A platform refresh replaces the original base and must carry every local
	// layer forward. The same-named original remains intact under its own name.
	base.Name = "platform renamed"
	base.Description = "platform v2"
	refreshed, changed, err := p.Import(base)
	if err != nil || !changed {
		t.Fatalf("refresh changed=%v err=%v", changed, err)
	}
	read, err := p.Input(refreshed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if read.Description != "platform v2\n\nlocal note" || len(read.Files) != 3 {
		t.Fatalf("refresh lost supplement: %+v", read)
	}
	data, err := os.ReadFile(filepath.Join(refreshed.SourceDir, "attachments", "base.txt"))
	if err != nil || string(data) != "original" {
		t.Fatalf("platform original changed: %q err=%v", data, err)
	}
}
