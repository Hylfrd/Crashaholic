package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/Hylfrd/Crashaholic/internal/settings"
)

func TestCredentialsCLISetListRemove(t *testing.T) {
	root := t.TempDir()
	cfg := settings.Config{Root: root}
	const (
		name   = "CTFAGENT_TEST_CLI_CREDENTIAL"
		secret = "cli-input-secret-that-must-not-be-printed"
	)
	t.Setenv(name, "")
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = writer.WriteString(secret + "\n"); err != nil {
		t.Fatal(err)
	}
	writer.Close()
	var setOutput bytes.Buffer
	if err = runCredentials(cfg, []string{"credentials", "set", name}, reader, io.Discard, json.NewEncoder(&setOutput)); err != nil {
		t.Fatal(err)
	}
	reader.Close()
	if strings.Contains(setOutput.String(), secret) || !strings.Contains(setOutput.String(), `"storage":"config"`) {
		t.Fatalf("set output=%s", setOutput.String())
	}
	resolution, err := settings.ResolveSecret(root, name)
	if err != nil || resolution.Source != "config" || resolution.Value != secret {
		t.Fatalf("resolution=%+v err=%v", resolution, err)
	}

	var listOutput bytes.Buffer
	if err = runCredentials(cfg, []string{"credentials", "list"}, os.Stdin, io.Discard, json.NewEncoder(&listOutput)); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(listOutput.String(), secret) || !strings.Contains(listOutput.String(), name) || !strings.Contains(listOutput.String(), `"source":"config"`) {
		t.Fatalf("list output=%s", listOutput.String())
	}

	var removeOutput bytes.Buffer
	if err = runCredentials(cfg, []string{"credentials", "remove", name}, os.Stdin, io.Discard, json.NewEncoder(&removeOutput)); err != nil {
		t.Fatal(err)
	}
	resolution, err = settings.ResolveSecret(root, name)
	if err != nil || resolution.Source != "missing" {
		t.Fatalf("removed credential resolution=%+v err=%v", resolution, err)
	}
}
