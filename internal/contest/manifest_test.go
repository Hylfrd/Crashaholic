package contest

import "testing"

func TestManifestRequiresConfirmedAndMatchingFiles(t *testing.T) {
	if err := (Manifest{}).Validate(nil); err == nil {
		t.Fatal("unknown file list accepted")
	}
	m := Manifest{Known: true}
	m.record("data.bin", false, []byte("ok"), nil)
	if err := m.Validate(map[string][]byte{"data.bin": []byte("ok")}); err != nil {
		t.Fatal(err)
	}
	if err := m.Validate(map[string][]byte{"data.bin": []byte("no")}); err == nil {
		t.Fatal("mismatched file accepted")
	}
	if err := m.Validate(nil); err == nil {
		t.Fatal("missing file accepted")
	}
}
