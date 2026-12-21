package contest

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestUnconfirmedMaterialsCannotPublish(t *testing.T) {
	for _, tc := range []struct {
		raw     string
		pending string
	}{
		{`{"challenge":{"id":"A"}}`, "清单"},
		{`{"data":{"challenge":{"id":"A"},"files":[]}}`, ""},
		{`{"challenge":{"id":"A","file_count":0}}`, ""},
		{`{"challenge":{"id":"A","requires_environment":true},"attachments":[]}`, "环境未就绪"},
		{`{"challenge":{"id":"A","has_container":true},"files":[],"active_instance":{"status":"running","endpoints":[{"url":"private"}]}}`, "尚未确认会话"},
	} {
		var obj map[string]any
		d := json.NewDecoder(strings.NewReader(tc.raw))
		d.UseNumber()
		if err := d.Decode(&obj); err != nil {
			t.Fatal(err)
		}
		detail, err := detailFields(obj, "A")
		if err != nil {
			t.Fatal(err)
		}
		err = detail.manifest.Validate(nil)
		if tc.pending == "" && err != nil || tc.pending != "" && (err == nil || !strings.Contains(err.Error(), tc.pending)) {
			t.Fatalf("%s: %v", tc.raw, err)
		}
		rec, _ := json.Marshal(detail.manifest)
		if strings.Contains(string(rec), "private") {
			t.Fatal("unexpected environment data in manifest")
		}
	}
	var m = Manifest{Known: true}
	m.record("data", false, []byte("ok"), nil)
	if m.Validate(map[string][]byte{"data": []byte("no")}) == nil || m.Validate(nil) == nil {
		t.Fatal("unverified file accepted")
	}
}
