package tui

import (
	"strings"
	"testing"

	"github.com/Hylfrd/Crashaholic/internal/runtime"
	"github.com/Hylfrd/Crashaholic/internal/settings"
	"github.com/gdamore/tcell/v2"
)

func backupSettings(t *testing.T) settings.Config {
	t.Helper()
	cfg, err := settings.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = settings.Update(cfg, "providers", func(c *settings.Config) error {
		c.Providers["relay"] = settings.Provider{
			Label: "Relay", Protocol: "openai", BaseURL: "https://relay.invalid/v1",
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = settings.Update(cfg, "models", func(c *settings.Config) error {
		for _, name := range []string{"primary", "backup-one", "backup-two"} {
			c.Models["relay/"+name] = settings.Model{
				ProviderID: "relay", Name: name, Stream: true, Window: 256,
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = settings.Update(cfg, "agents", func(c *settings.Config) error {
		role := c.Agents["main"]
		role.Model = "relay/primary"
		c.Agents["main"] = role
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestModelSwitchAppearsInManualAndAutoSidebar(t *testing.T) {
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	screen.SetSize(120, 30)
	for _, mode := range []string{"manual", "auto"} {
		a := &app{
			screen: screen, w: 120, h: 30, selected: 0, member: -1,
			board: board{
				Mode: mode,
				ModelSwitches: []runtime.ModelSwitch{{
					Role: "solver", Profile: "sub2api/ccode/deepseek-v4.1-flash", Index: 1,
				}},
			},
		}
		a.team(topic{}, session{})
		var out strings.Builder
		for y := 18; y < 25; y++ {
			for x := 94; x < 120; {
				r, _, _, width := screen.GetContent(x, y)
				out.WriteRune(r)
				x += max(1, width)
			}
			out.WriteByte('\n')
		}
		got := out.String()
		if !strings.Contains(got, "模型切换") || !strings.Contains(got, "Solver") || !strings.Contains(got, "deepseek") {
			t.Fatalf("%s sidebar missing switch hint:\n%s", mode, got)
		}
	}
}

func TestRoleBackupModelAddEditAndDelete(t *testing.T) {
	cfg := backupSettings(t)
	a := &app{cfg: cfg}
	fields := rolePreferences(a.cfg)
	add := -1
	for i, field := range fields {
		if field.label == "添加备用模型" {
			add = i
			break
		}
	}
	if add < 0 || fields[add].action == nil {
		t.Fatal("missing add-backup action")
	}
	fields[add].action(a)
	if a.prefs.edit == nil || len(a.prefs.edit.options) != 2 {
		t.Fatalf("backup picker=%+v", a.prefs.edit)
	}
	if err := a.prefs.edit.submit(a, "relay/backup-one"); err != nil {
		t.Fatal(err)
	}
	if got := a.cfg.Agents["main"].BackupModels; len(got) != 1 || got[0] != "relay/backup-one" {
		t.Fatalf("backups=%v", got)
	}
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	screen.SetSize(110, 30)
	a.screen, a.w, a.h, a.settings, a.ctx = screen, 110, 30, true, t.Context()
	a.prefs = preferences{page: 1}
	a.draw()
	var rendered strings.Builder
	for y := 0; y < 30; y++ {
		for x := 0; x < 110; {
			r, _, _, width := screen.GetContent(x, y)
			rendered.WriteRune(r)
			x += max(1, width)
		}
		rendered.WriteByte('\n')
	}
	if got := rendered.String(); !strings.Contains(got, "备用模型 1") || !strings.Contains(got, "[删除]") || !strings.Contains(got, "添加备用模型") {
		t.Fatalf("backup controls not rendered:\n%s", got)
	}
	a.deleteProvider("relay")
	if err := a.prefs.edit.submit(a, "确认删除"); err == nil {
		t.Fatal("deleted a provider whose model remains in a backup route")
	}
	if _, ok := a.cfg.Providers["relay"]; !ok {
		t.Fatal("provider disappeared after rejected delete")
	}

	fields = rolePreferences(a.cfg)
	var backup preference
	for _, field := range fields {
		if field.label == "备用模型 1" {
			backup = field
			break
		}
	}
	if backup.set == nil || backup.remove == nil {
		t.Fatal("backup row lacks edit or delete button")
	}
	if err := backup.set(&a.cfg, "relay/primary"); err == nil {
		t.Fatal("accepted primary model as backup")
	}
	backup.remove(a)
	if got := a.cfg.Agents["main"].BackupModels; len(got) != 0 {
		t.Fatalf("backup was not removed: %v", got)
	}
	reloaded, err := settings.Load(a.cfg.Root)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.Agents["main"].BackupModels) != 0 {
		t.Fatalf("removed backup was persisted: %v", reloaded.Agents["main"].BackupModels)
	}
}
