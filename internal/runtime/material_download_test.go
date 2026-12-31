package runtime

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func TestMaterialBatchPersistsAndDispatchesReadyFiles(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Providers["fixture"] = settings.Provider{Protocol: "openai", BaseURL: "http://localhost/v1"}
	cfg.Models["default"] = settings.Model{ProviderID: "fixture", Name: "fixture"}
	cfg.Servers["fixture"] = contest.Config{URL: "http://fixture.invalid"}
	p, err := project.Create(cfg.Root, "material-jobs", "manual")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	r, err := Open(t.Context(), p, cfg, func(context.Context, agent.Config, agent.LocalTurn) (string, error) {
		return "ok", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	if err := r.Configure("fixture", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if err := r.PauseFromUI(true); err != nil {
		t.Fatal(err)
	}
	payload := materialBatchPayload{
		Server: "fixture", ExternalID: "job-1", Name: "queued material",
		Description: "job description", Hints: []string{"one hint"},
	}
	files := []materialInputFile{{Name: "note.txt", Data: []byte("streamed")}}
	batch, err := r.queueMaterialBatch(payload, files)
	if err != nil {
		t.Fatal(err)
	}
	if same, err := r.queueMaterialBatch(payload, files); err != nil || same != batch {
		t.Fatalf("identical material not reused: %s, %v", same, err)
	}
	if _, err := r.queueMaterialBatch(payload, []materialInputFile{{Name: "note.txt", Data: []byte("changed")}}); err == nil {
		t.Fatal("a different file silently reused the pending batch")
	}
	if err := r.PauseFromUI(false); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		var status string
		err := p.DB.QueryRow("SELECT status FROM material_batches WHERE id=?", batch).Scan(&status)
		if err == nil && status == "complete" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("material batch did not complete: status=%q err=%v", status, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	challenges, err := p.Challenges()
	if err != nil || len(challenges) != 1 {
		t.Fatalf("challenges=%+v err=%v", challenges, err)
	}
	in, err := p.Input(challenges[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Files) != 1 || in.Files[0].Name != "note.txt" {
		t.Fatalf("material files=%+v", in.Files)
	}
	data, err := os.ReadFile(in.Files[0].Path)
	if err != nil || string(data) != "streamed" {
		t.Fatalf("file=%q err=%v", data, err)
	}
	var manifest contest.Manifest
	if err := json.Unmarshal(in.Manifest, &manifest); err != nil || len(manifest.Files) != 1 || manifest.Files[0].Digest != in.Files[0].SHA256 {
		t.Fatalf("manifest=%+v err=%v", manifest, err)
	}
}

func TestMaterialStatusExposedOnlyForActiveBatch(t *testing.T) {
	r := retryFixture(t, func(context.Context, agent.Config, agent.LocalTurn) (string, error) {
		return "ok", nil
	})
	main, err := r.P.Session(r.P.Info.MainID)
	if err != nil {
		t.Fatal(err)
	}
	exposed := func() bool {
		for _, available := range r.mainTools(main) {
			if available.Name() == "material_status" {
				return true
			}
		}
		return false
	}
	if exposed() {
		t.Fatal("material_status exposed without any material batch")
	}
	now := time.Now().UnixMilli()
	if _, err := r.P.DB.Exec(`INSERT INTO material_batches
 (id,server,external_id,payload,status,error,created_ms,updated_ms)
 VALUES('batch','fixture','external','{}','pending','',?,?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if !exposed() {
		t.Fatal("material_status hidden for pending batch")
	}
	if _, err := r.P.DB.Exec("UPDATE material_batches SET status='running' WHERE id='batch'"); err != nil {
		t.Fatal(err)
	}
	if !exposed() {
		t.Fatal("material_status hidden for running batch")
	}
	if _, err := r.P.DB.Exec("UPDATE material_batches SET status='failed' WHERE id='batch'"); err != nil {
		t.Fatal(err)
	}
	if exposed() {
		t.Fatal("material_status remained exposed for failed batch")
	}
	if _, err := r.P.DB.Exec("UPDATE material_batches SET status='complete' WHERE id='batch'"); err != nil {
		t.Fatal(err)
	}
	if exposed() {
		t.Fatal("material_status remained exposed for complete batch")
	}
}
