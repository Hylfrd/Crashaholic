package tui

import (
	"strings"
	"testing"

	"github.com/Hylfrd/Crashaholic/internal/autonomy"
	"github.com/gdamore/tcell/v2"
)

func TestAutoProjectPanelEditsMultiFlagAndHintSettings(t *testing.T) {
	panel := &autoProjectPanel{
		before: autonomy.RuntimeSettings{
			MaxEnvironments: 3, MaxSolvers: 4,
			DefaultCompletionRule: "provider", DefaultHintLimit: 0,
		},
		next: autonomy.RuntimeSettings{
			MaxEnvironments: 3, MaxSolvers: 4,
			DefaultCompletionRule: "provider", DefaultHintLimit: 0,
		},
		provider: "tsecbench",
	}
	panel.row = autoSettingEnvironments
	if err := panel.apply("2"); err != nil {
		t.Fatal(err)
	}
	panel.row = autoSettingSolvers
	if err := panel.apply("6"); err != nil {
		t.Fatal(err)
	}
	panel.row = autoSettingHints
	if err := panel.apply("1"); err != nil {
		t.Fatal(err)
	}
	values := panel.values()
	if values[autoSettingEnvironments] != "2" || values[autoSettingSolvers] != "6" ||
		values[autoSettingHints] != "1" || values[autoSettingRule] != "Provider 完成状态" {
		t.Fatalf("values = %+v", values)
	}
	if got := autoCompletionLabel("all"); got != "Flag 数量全部通过" {
		t.Fatalf("all label = %q", got)
	}
}

func TestAutoProjectPanelRendersAutoSpecificCopy(t *testing.T) {
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	screen.SetSize(120, 24)
	a := app{
		screen: screen, w: 120, h: 24,
		board: board{Name: "evaluation", Mode: "auto", Phase: "运行中",
			Auto: &autoBoard{Provider: "tsecbench", Phase: "running"}},
		autoPanel: &autoProjectPanel{
			provider: "tsecbench",
			before: autonomy.RuntimeSettings{MaxEnvironments: 3, MaxSolvers: 4,
				DefaultCompletionRule: "provider"},
			next: autonomy.RuntimeSettings{MaxEnvironments: 3, MaxSolvers: 4,
				DefaultCompletionRule: "provider"},
		},
	}
	a.drawAutoProjectPanel()
	var rendered strings.Builder
	for y := range a.h {
		for x := range a.w {
			r, _, _, _ := screen.GetContent(x, y)
			rendered.WriteRune(r)
		}
		rendered.WriteByte('\n')
	}
	text := strings.ReplaceAll(rendered.String(), " ", "")
	for _, want := range []string{"自动评测设置", "默认完成规则", "默认 Hint 上限", "Provider 完成状态", "多 Flag"} {
		if !strings.Contains(text, strings.ReplaceAll(want, " ", "")) {
			t.Fatalf("panel missing %q:\n%s", want, text)
		}
	}
}
