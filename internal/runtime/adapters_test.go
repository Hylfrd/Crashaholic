package runtime

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/Hylfrd/Crashaholic/agent"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

const adapterFixture = `
import json
import os
import sys

def send(value):
    print(json.dumps(value, ensure_ascii=False), flush=True)

def result(message_id, value, is_error=False):
    send({"jsonrpc":"2.0","id":message_id,"result":{
        "structuredContent": value,
        "content": [{"type":"text","text":json.dumps(value, ensure_ascii=False)}],
        "isError": is_error,
    }})

def rpc_result(message_id, value):
    send({"jsonrpc":"2.0","id":message_id,"result":value})

for line in sys.stdin:
    message = json.loads(line)
    method = message.get("method", "")
    message_id = message.get("id")
    if message_id is None:
        continue
    if method == "initialize":
        rpc_result(message_id, {
            "protocolVersion":"2025-06-18",
            "capabilities":{"tools":{}},
            "serverInfo":{"name":"fixture-adapter","version":"1"},
        })
    elif method == "tools/list":
        rpc_result(message_id, {"tools":[
            {
                "name":"normalize_catalog",
                "description":"Return a normalized read-only catalogue.",
                "inputSchema":{"type":"object","properties":{
                    "scope":{"type":"string"}
                }},
                "annotations":{"readOnlyHint":True,"destructiveHint":False}
            },
            {
                "name":"submit_native",
                "description":"Stateful native submission.",
                "inputSchema":{"type":"object","required":["answer"],"properties":{
                    "answer":{"type":"string"}
                }}
            }
        ]})
    elif method == "tools/call":
        params = message.get("params", {})
        name = params.get("name")
        arguments = params.get("arguments", {})
        if name == "normalize_catalog":
            state_dir = os.environ.get("CTFAGENT_ADAPTER_STATE_DIR", "")
            counter_path = os.path.join(state_dir, "counter.txt") if state_dir else ""
            count = 0
            if counter_path and os.path.exists(counter_path):
                count = int(open(counter_path).read().strip() or "0")
            count += 1
            if counter_path:
                with open(counter_path, "w") as handle:
                    handle.write(str(count))
            result(message_id, {
                "items":[{"id":"T-1","title":"fixture","scope":arguments.get("scope","")}],
                "token_mapped": bool(os.environ.get("ADAPTER_TOKEN")),
                "state_dir": bool(os.environ.get("CTFAGENT_ADAPTER_STATE_DIR")),
                "state_count": count,
                "version":"VERSION_PLACEHOLDER",
            })
        elif name == "submit_native":
            result(message_id, {"correct":arguments.get("answer") == "flag{ok}"})
        else:
            result(message_id, {"error":"unknown test tool"}, True)
    else:
        send({"jsonrpc":"2.0","id":message_id,"error":{"code":-32601,"message":"unsupported"}})
`

func adapterTestRuntime(t *testing.T) *Engine {
	t.Helper()
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, err := project.Create(cfg.Root, "adapter-project", "auto")
	if err != nil {
		t.Fatal(err)
	}
	r, err := Open(t.Context(), p, cfg, func(context.Context, agent.Config, agent.LocalTurn) (string, error) {
		return "", nil
	})
	if err != nil {
		_ = p.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); _ = p.Close() })
	return r
}

func adapterManifestFixture(version string, readOnly, allow []string) map[string]any {
	return map[string]any{
		"version": 1, "name": "demo", "description": "Version " + version,
		"command": "python", "args": []any{"server.py"},
		"allow": allow, "read_only": readOnly, "exposure": "direct",
		"secrets": map[string]any{"ADAPTER_TOKEN": "CTFAGENT_ADAPTER_DEMO_TOKEN"},
	}
}

func TestProjectAdapterAuthorTestActivateSelectAndRollback(t *testing.T) {
	t.Setenv("CTFAGENT_ADAPTER_DEMO_TOKEN", "adapter-secret")
	r := adapterTestRuntime(t)
	main, err := r.P.Session(r.P.Info.MainID)
	if err != nil {
		t.Fatal(err)
	}
	toolNames := map[string]bool{}
	for _, candidate := range r.mainTools(main) {
		toolNames[candidate.Name()] = true
	}
	for _, name := range []string{"adapter_write", "adapter_test", "adapter_activate", "adapter_rollback", "adapter_select"} {
		if !toolNames[name] {
			t.Fatalf("Main tool %s is missing", name)
		}
	}
	script := strings.ReplaceAll(adapterFixture, "VERSION_PLACEHOLDER", "v1")
	if _, err := r.writeAdapterFile("demo", "server.py", script); err != nil {
		t.Fatal(err)
	}
	manifestV1 := adapterManifestFixture("v1", []string{"normalize_catalog"}, []string{"normalize_catalog", "submit_native"})
	raw, _ := json.Marshal(manifestV1)
	if _, err := r.writeAdapterFile("demo", adapterManifestName, string(raw)); err != nil {
		t.Fatal(err)
	}
	trial, err := r.testAdapter("demo", "normalize_catalog", `{"scope":"draft"}`)
	if err != nil || !strings.Contains(marshal(trial), `"token_mapped":true`) ||
		!strings.Contains(marshal(trial), `"state_dir":true`) || !strings.Contains(marshal(trial), `"state_count":1`) {
		t.Fatalf("test=%v err=%v", trial, err)
	}
	activated, err := r.activateAdapter("demo")
	if err != nil || !strings.Contains(marshal(activated), `"active":true`) {
		t.Fatalf("activate=%v err=%v", activated, err)
	}
	record, ok, err := r.activeAdapter("demo")
	if err != nil || !ok || !strings.HasPrefix(record.Directory, r.P.Dir) {
		t.Fatalf("active=%+v ok=%v err=%v", record, ok, err)
	}
	firstDigest := record.Digest
	if _, err := r.selectAdapter("demo"); err != nil {
		t.Fatal(err)
	}
	options, _ := r.Options()
	if options.Server != "adapter:demo" || !r.PlatformExists(options.Server) {
		t.Fatalf("server=%q exists=%v", options.Server, r.PlatformExists(options.Server))
	}
	if !slices.Contains(r.PlatformKeys(), "adapter:demo") {
		t.Fatalf("platform keys=%v", r.PlatformKeys())
	}
	var followups int
	if err := r.P.DB.QueryRow("SELECT count(*) FROM turns WHERE request_key LIKE 'platform-setup:adapter:demo:%'").Scan(&followups); err != nil || followups == 0 {
		t.Fatalf("adapter follow-up turns=%d err=%v", followups, err)
	}
	session, err := r.openPlatform(context.Background(), options.Server)
	if err != nil {
		t.Fatal(err)
	}
	value, err := session.Call(context.Background(), "normalize_catalog", map[string]any{"scope": "active"})
	_ = session.Close()
	if err != nil || !strings.Contains(marshal(value), `"version":"v1"`) || !strings.Contains(marshal(value), `"state_count":2`) {
		t.Fatalf("call=%v err=%v", value, err)
	}

	scriptV2 := strings.ReplaceAll(adapterFixture, "VERSION_PLACEHOLDER", "v2")
	if _, err := r.writeAdapterFile("demo", "server.py", scriptV2); err != nil {
		t.Fatal(err)
	}
	if _, err := r.activateAdapter("demo"); err != nil {
		t.Fatal(err)
	}
	second, _, _ := r.activeAdapter("demo")
	if second.Digest == firstDigest {
		t.Fatal("adapter version did not change")
	}
	if _, err := r.rollbackAdapter("demo", ""); err != nil {
		t.Fatal(err)
	}
	rolled, _, _ := r.activeAdapter("demo")
	if rolled.Digest != firstDigest {
		t.Fatalf("rollback digest=%s want=%s", rolled.Digest, firstDigest)
	}
}

func TestAdapterCredentialFallsBackToEncryptedConfig(t *testing.T) {
	const name = "CTFAGENT_ADAPTER_DEMO_TOKEN"
	t.Setenv(name, "")
	r := adapterTestRuntime(t)
	if err := settings.SetCredential(r.Config.Root, name, "encrypted-adapter-secret"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.writeAdapterFile("demo", "server.py", adapterFixture); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(adapterManifestFixture("v1", []string{"normalize_catalog"}, []string{"normalize_catalog"}))
	if _, err := r.writeAdapterFile("demo", adapterManifestName, string(raw)); err != nil {
		t.Fatal(err)
	}
	trial, err := r.testAdapter("demo", "normalize_catalog", `{"scope":"encrypted"}`)
	if err != nil || !strings.Contains(marshal(trial), `"token_mapped":true`) {
		t.Fatalf("encrypted adapter credential was not passed explicitly: test=%v err=%v", trial, err)
	}
}

func TestAdapterTestRejectsUndeclaredSideEffectMethod(t *testing.T) {
	t.Setenv("CTFAGENT_ADAPTER_DEMO_TOKEN", "adapter-secret")
	r := adapterTestRuntime(t)
	if _, err := r.writeAdapterFile("demo", "server.py", adapterFixture); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(adapterManifestFixture("v1", []string{"normalize_catalog"}, []string{"normalize_catalog", "submit_native"}))
	if _, err := r.writeAdapterFile("demo", adapterManifestName, string(raw)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.testAdapter("demo", "submit_native", `{"answer":"flag{ok}"}`); err == nil {
		t.Fatal("adapter_test accepted a side-effect method that was not declared read-only")
	}
}

func TestAdapterManifestCannotMapCoreCredentials(t *testing.T) {
	t.Setenv("CTFAGENT_PROVIDER_SECRET_API_KEY", "must-not-be-exposed")
	t.Setenv("CTFAGENT_ADAPTER_DEMO_TOKEN", "adapter-secret")
	r := adapterTestRuntime(t)
	if _, err := r.writeAdapterFile("demo", "server.py", adapterFixture); err != nil {
		t.Fatal(err)
	}
	manifest := adapterManifestFixture("v1", []string{"normalize_catalog"}, []string{"normalize_catalog"})
	manifest["secrets"] = map[string]any{"LEAK": "CTFAGENT_PROVIDER_SECRET_API_KEY"}
	raw, _ := json.Marshal(manifest)
	if _, err := r.writeAdapterFile("demo", adapterManifestName, string(raw)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.activateAdapter("demo"); err == nil || !strings.Contains(err.Error(), "CTFAGENT_ADAPTER_DEMO_") {
		t.Fatalf("err=%v", err)
	}
}
