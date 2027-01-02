package runtime

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func TestJSONPointerEscapesAndRejectsInvalidTokens(t *testing.T) {
	var root any
	decoder := json.NewDecoder(strings.NewReader(`{"a/b":{"~key":["zero","one"]},"":42}`))
	decoder.UseNumber()
	if err := decoder.Decode(&root); err != nil {
		t.Fatal(err)
	}
	for pointer, want := range map[string]string{
		"/a~1b/~0key/1": "one",
		"/":             "42",
	} {
		value, err := jsonPointer(root, pointer)
		if err != nil || fmt.Sprint(value) != want {
			t.Fatalf("%s: %#v, %v", pointer, value, err)
		}
	}
	for _, pointer := range []string{"missing", "/a~2b", "/a~1b/~0key/01", "/absent"} {
		if _, err := jsonPointer(root, pointer); err == nil {
			t.Fatalf("accepted invalid pointer %q", pointer)
		}
	}
}

func TestObservationTextPagePreservesUTF8(t *testing.T) {
	const text = "a界b"
	page, start, end, err := observationTextPage(text, 0, 2)
	if err != nil || page != "a" || start != 0 || end != 1 {
		t.Fatalf("page=%q start=%d end=%d err=%v", page, start, end, err)
	}
	// A byte offset inside "界" aligns down to its start and still advances by
	// one complete rune even when the requested limit is only one byte.
	page, start, end, err = observationTextPage(text, 2, 1)
	if err != nil || page != "界" || start != 1 || end != 4 {
		t.Fatalf("aligned page=%q start=%d end=%d err=%v", page, start, end, err)
	}
	page, start, end, err = observationTextPage(text, 1, 3)
	if err != nil || page != "界" || start != 1 || end != 4 {
		t.Fatalf("page=%q start=%d end=%d err=%v", page, start, end, err)
	}
	if _, _, _, err := observationTextPage(text, 6, 1); err == nil {
		t.Fatal("accepted an out-of-range byte offset")
	}
	if got := prefixUTF8(text, 2); got != "a" {
		t.Fatalf("prefix=%q", got)
	}
}

func TestRegisteredFileNameRejectsTraversal(t *testing.T) {
	for _, name := range []string{"../x", "dir/file", "dir\\file", "x\x00y", "", "name."} {
		if validRegisteredFileName(name) {
			t.Fatalf("accepted %q", name)
		}
	}
	for _, name := range []string{"note.txt", "题目.tar.gz", ".hidden"} {
		if !validRegisteredFileName(name) {
			t.Fatalf("rejected %q", name)
		}
	}
}

func TestObservationPersistsAcrossTurnIndexes(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, err := project.Create(cfg.Root, "persistent-observations", "manual")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	r, err := OpenPaused(t.Context(), p, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	raw := json.RawMessage(`{"flag":"sample-value","nested":{"answer":42}}`)
	text := `{"ok":true,"flag":"sample-value","nested":{"answer":42}}`
	var data any
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	if err := decoder.Decode(&data); err != nil {
		t.Fatal(err)
	}
	first := newObservationIndex(p, "fixture")
	ref := first.add("challenge.read", raw, text, data)
	if ref == "" {
		t.Fatal("missing observation ref")
	}

	// A new index models a later turn: it has no in-memory entries from the
	// first turn and must recover the record and JSON pointer data from SQLite.
	second := newObservationIndex(p, "fixture")
	item, ok := second.get(ref)
	arg, err := jsonPointer(item.args, "/flag")
	if !ok || item.text != text || err != nil || arg != "sample-value" {
		t.Fatalf("cross-turn observation missing: ok=%v item=%+v", ok, item)
	}
	value, err := second.pointer(ref, pointerRef{From: "/nested/answer"})
	if err != nil || fmt.Sprint(value) != "42" {
		t.Fatalf("persisted JSON pointer=%v err=%v", value, err)
	}
	if _, ok := newObservationIndex(p, "another-server").get(ref); ok {
		t.Fatal("observation was readable through a different server binding")
	}
}

func TestObservationRetentionUsesByteBudgetNotRowCount(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, err := project.Create(cfg.Root, "retained-observations", "manual")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	r, err := OpenPaused(t.Context(), p, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	index := newObservationIndex(p, "fixture")
	first := ""
	for i := 0; i < 160; i++ {
		text := fmt.Sprintf(`{"value":%d}`, i)
		raw := json.RawMessage(fmt.Sprintf(`{"i":%d}`, i))
		ref := index.add("read", raw, text, text)
		if ref == "" {
			t.Fatalf("missing observation ref at %d", i)
		}
		if i == 0 {
			first = ref
		}
	}
	if _, ok := newObservationIndex(p, "fixture").get(first); !ok {
		t.Fatal("old observation was evicted solely because more than 128 rows existed")
	}
	if observationByteBudget("web") != 64<<20 || observationByteBudget("fixture") != 32<<20 {
		t.Fatalf("unexpected budgets web=%d fixture=%d", observationByteBudget("web"), observationByteBudget("fixture"))
	}
}

func TestChallengeRegistrationRequiresLiveProject(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, err := project.Create(cfg.Root, "registration-availability", "manual")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	r, err := OpenPaused(t.Context(), p, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	find := func(tools []tool.CoreTool) bool {
		for _, candidate := range tools {
			if candidate.Name() == "challenge_from_observation" {
				return true
			}
		}
		return false
	}
	index := newObservationIndex(p, "fixture")
	discovery := contest.Discovery{Tools: []contest.Tool{}}
	if find(r.registrationTools("fixture", index, false, false, discovery)) {
		t.Fatal("challenge registration was exposed while the project was not live")
	}
	if !find(r.registrationTools("fixture", index, true, false, discovery)) {
		t.Fatal("challenge registration was hidden from a live internal Main turn")
	}
}

func TestChallengeRegistrationPersistsAttachmentDownloadURL(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Providers["fixture"] = settings.Provider{Protocol: "openai", BaseURL: "http://localhost/v1"}
	cfg.Models["default"] = settings.Model{ProviderID: "fixture", Name: "fixture"}
	cfg.Servers["fixture"] = contest.Config{URL: "http://fixture.invalid"}
	p, err := project.Create(cfg.Root, "registration-url", "manual")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	r, err := Open(t.Context(), p, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	if err := r.Configure("fixture", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if !r.live("fixture") {
		t.Fatal("fixture project is not live")
	}
	list := map[string]any{
		"challenges": []any{map[string]any{
			"id": "challenge-1", "title": "样例", "category_name": "Reverse", "description": "description",
			"attachments": []any{map[string]any{
				"download_url": "https://download.imxbt.cn/ctf/ISCTF2026/Reverse/ISCTF-Boss-win32-x64.zip",
				"filename":     "sample.zip",
			}},
		}},
	}
	text := marshal(list)
	var data any
	if err := json.Unmarshal([]byte(text), &data); err != nil {
		t.Fatal(err)
	}
	index := newObservationIndex(p, "fixture")
	ref := index.add("list_challenges", json.RawMessage(`{}`), text, data)
	if ref == "" {
		t.Fatal("missing observation ref")
	}
	var spec registrationSpec
	if err := json.Unmarshal([]byte(`{
		"external_id":{"from":"/challenges/0/id"},
		"name":{"from":"/challenges/0/title"},
		"description":{"from":"/challenges/0/description"},
		"category":{"from":"/challenges/0/category_name"},
		"attachments":[{"name":"sample.zip","url":{"from":"/challenges/0/attachments/0/download_url"}}]
	}`), &spec); err != nil {
		t.Fatal(err)
	}
	result, err := r.challengeFromObservation(t.Context(), "fixture", index, ref, spec)
	if err != nil {
		t.Fatal(err)
	}
	batch := result.(importResult).MaterialBatch
	if batch == "" {
		t.Fatal("missing material batch")
	}
	var downloadURL, status, target string
	if err := p.DB.QueryRow("SELECT url,status,target FROM material_downloads WHERE batch_id=?", batch).Scan(&downloadURL, &status, &target); err != nil {
		t.Fatal(err)
	}
	if downloadURL != "https://download.imxbt.cn/ctf/ISCTF2026/Reverse/ISCTF-Boss-win32-x64.zip" || status != "pending" || !strings.HasSuffix(target, ".part") {
		t.Fatalf("attachment was queued without its URL: url=%q status=%q target=%q", downloadURL, status, target)
	}
}

func TestChallengeRegistrationAcceptsLiteralStableIdentity(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Providers["fixture"] = settings.Provider{Protocol: "openai", BaseURL: "http://localhost/v1"}
	cfg.Models["default"] = settings.Model{ProviderID: "fixture", Name: "fixture"}
	cfg.Servers["fixture"] = contest.Config{URL: "http://fixture.invalid"}
	p, err := project.Create(cfg.Root, "registration-literal", "manual")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	r, err := Open(t.Context(), p, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	if err := r.Configure("fixture", "", "", nil); err != nil {
		t.Fatal(err)
	}
	index := newObservationIndex(p, "fixture")
	payload := map[string]any{"description": "original description"}
	text := marshal(payload)
	ref := index.add("read_challenge", json.RawMessage(`{"id":"stable-1"}`), text, payload)
	var spec registrationSpec
	if err := json.Unmarshal([]byte(`{
		"external_id":"stable-1",
		"name":"Stable Name",
		"description":{"from":"/description"}
	}`), &spec); err != nil {
		t.Fatal(err)
	}
	result, err := r.challengeFromObservation(t.Context(), "fixture", index, ref, spec)
	if err != nil {
		t.Fatal(err)
	}
	got := result.(importResult)
	if got.ExternalID != "stable-1" || got.Name != "Stable Name" {
		t.Fatalf("literal identity result=%+v", got)
	}
}
