package settings

import "testing"

func TestExtensionLifetimeValidation(t *testing.T) {
	v := Tool{Kind: "MCP", Name: "counter", Path: "counter", Allow: []string{"read"}}
	for _, value := range []string{"", "turn", "session"} {
		v.Lifetime = value
		if err := v.Validate(); err != nil {
			t.Fatal(value, err)
		}
	}
	v.Lifetime = "pool"
	if v.Validate() == nil {
		t.Fatal("unknown lifetime accepted")
	}
	v.Lifetime = "session"
	v.Path = "https://example.org/"
	if v.Validate() == nil {
		t.Fatal("HTTP session lifetime accepted")
	}
	v = Tool{Kind: "CLI", Name: "counter", Path: "counter", Lifetime: "session"}
	if v.Validate() == nil {
		t.Fatal("CLI lifetime accepted")
	}
}
