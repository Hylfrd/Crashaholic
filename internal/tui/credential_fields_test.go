package tui

import (
	"testing"

	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func TestCredentialRelatedPreferenceRows(t *testing.T) {
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = settings.Update(cfg, "providers", func(next *settings.Config) error {
		next.Providers["fixture"] = settings.Provider{
			Label: "Fixture", Protocol: "openai", BaseURL: "https://provider.example/v1",
			BaseURLEnv: "CTF_TEST_PROVIDER_BASE_URL", APIKey: "local-token",
			APIKeyEnv: "CTF_TEST_PROVIDER_TOKEN",
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = settings.Update(cfg, "mcp", func(next *settings.Config) error {
		next.Servers["fixture"] = contest.Config{
			URL: "https://mcp.example/mcp", URLEnv: "CTF_TEST_MCP_BASE_URL",
			Token: "local-token", TokenEnv: "CTF_TEST_MCP_TOKEN",
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = settings.Update(cfg, "api", func(next *settings.Config) error {
		next.APIs["fixture"] = settings.APIConfig{
			Endpoint: "https://api.example", EndpointEnv: "CTF_TEST_API_BASE_URL",
			Token: "local-token", TokenEnv: "CTF_TEST_API_TOKEN",
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	api := apiPreferences(cfg, "fixture")
	wantExact := []string{"地址", "地址变量名", "Token", "Token变量名", "验证连接"}
	if len(api) != len(wantExact) {
		t.Fatalf("API fields=%+v", api)
	}
	for i, label := range wantExact {
		if api[i].label != label {
			t.Fatalf("API row %d=%q want %q", i, api[i].label, label)
		}
	}
	if api[0].set == nil || api[1].set == nil || !api[2].secret || api[2].set == nil || api[3].set == nil || api[4].action == nil {
		t.Fatalf("API credential fields are incomplete: %+v", api)
	}
	if api[1].value != "CTF_TEST_API_BASE_URL" || api[3].value != "CTF_TEST_API_TOKEN" {
		t.Fatalf("API variable names were not preserved: %+v", api)
	}

	p := preferences{page: 3, profile: "fixture"}
	mcp := p.fields(cfg)
	if len(mcp) != len(wantExact) {
		t.Fatalf("MCP fields=%+v", mcp)
	}
	for i, label := range wantExact {
		if mcp[i].label != label {
			t.Fatalf("MCP row %d=%q want %q", i, mcp[i].label, label)
		}
	}
	if mcp[0].set == nil || mcp[1].set == nil || !mcp[2].secret || mcp[2].set == nil || mcp[3].set == nil || mcp[4].action == nil {
		t.Fatalf("MCP credential fields are incomplete: %+v", mcp)
	}

	providers := providerPreferences(cfg, "fixture")
	wantProvider := []string{"显示名称", "API 协议", "地址", "地址变量名", "Token", "Token变量名", "获取模型列表", "验证连接"}
	if len(providers) != len(wantProvider) {
		t.Fatalf("provider fields=%+v", providers)
	}
	for i, label := range wantProvider {
		if providers[i].label != label {
			t.Fatalf("provider row %d=%q want %q", i, providers[i].label, label)
		}
	}
	if providers[2].set == nil || providers[3].set == nil || !providers[4].secret || providers[4].set == nil || providers[5].set == nil || providers[6].action == nil || providers[7].action == nil {
		t.Fatalf("provider fields are incomplete: %+v", providers)
	}
	if err := api[3].set(&cfg, "CTF_TEST_API_BASE_URL"); err == nil {
		t.Fatal("API Token variable accepted the address variable name")
	}
	if err := api[1].set(&cfg, "CTF_TEST_API_TOKEN"); err == nil {
		t.Fatal("API address variable accepted the Token variable name")
	}
	if err := mcp[3].set(&cfg, "CTF_TEST_MCP_BASE_URL"); err == nil {
		t.Fatal("MCP Token variable accepted the address variable name")
	}
	if err := providers[5].set(&cfg, "CTF_TEST_PROVIDER_BASE_URL"); err == nil {
		t.Fatal("provider Token variable accepted the address variable name")
	}
}
