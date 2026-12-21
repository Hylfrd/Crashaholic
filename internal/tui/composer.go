package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/Autumn-27/artex/internal/project"
	"github.com/gdamore/tcell/v2"
)

type composer struct {
	contestConfig    bool
	columns, target  int
	moving, dragging bool
	pickCaret        func(int, int, bool)
	files            []project.Upload
	index            int
	path             *editor
	matches          []string
	pick             int
	paste            []rune
	generation       int
	cancel           context.CancelFunc
}
type clipResult struct {
	generation int
	paths      []string
	png        []byte
	text       string
	err        error
}

func isContestDocument(v string) bool {
	lower := strings.ToLower(v)
	if strings.Contains(lower, `"mcpservers"`) || strings.Contains(lower, `"authorization"`) && strings.Contains(lower, `"headers"`) {
		return true
	}
	if strings.Contains(lower, `\u`) {
		var spec struct{ MCPServers json.RawMessage }
		return json.Unmarshal([]byte(v), &spec) == nil && spec.MCPServers != nil
	}
	return false
}

func (a *app) contestDraft() bool {
	if !a.compose.contestConfig && isContestDocument(string(a.draft.text)) {
		a.compose.contestConfig = true
	}
	return a.compose.contestConfig
}

func (a *app) resetComposer() {
	if a.compose.cancel != nil {
		a.compose.cancel()
	}
	a.compose = composer{generation: a.compose.generation + 1}
}

func (a *app) paste(start bool) {
	a.pasted = start
	if a.contestPasteTarget() {
		if !start {
			a.pasteContest(string(a.compose.paste))
		}
		a.compose.paste = nil
		return
	}
	if a.settings || a.panelOptions != nil || a.modelMenu != nil {
		return
	}
	if start {
		if a.backend != nil && a.form == "" && a.member >= 0 {
			a.begin("chat")
		}
		a.compose.paste = nil
	} else if a.form == "chat" {
		v := string(a.compose.paste)
		a.compose.paste = nil
		a.insertPaste(v)
	}
}
func (a *app) pasteKey(e *tcell.EventKey) {
	var r rune
	switch e.Key() {
	case tcell.KeyRune:
		r = e.Rune()
	case tcell.KeyEnter, tcell.KeyLF:
		r = '\n'
	case tcell.KeyTab:
		r = '\t'
	default:
		return
	}
	if len(a.compose.paste) <= 1<<20 {
		a.compose.paste = append(a.compose.paste, r)
	}
}
func (a *app) insertPaste(v string) {
	if v == "" {
		return
	}
	if a.compose.path == nil && isContestDocument(v) {
		a.compose.contestConfig = true
	} else if a.compose.path == nil {
		if paths := pastedPaths(v); len(paths) > 0 {
			a.attach(paths, nil)
			return
		}
	}
	edit := &a.draft
	if a.compose.path != nil {
		edit = a.compose.path
	}
	runes := []rune(strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) || r == '\n' {
			return r
		}
		return ' '
	}, strings.ReplaceAll(v, "\r\n", "\n")))
	if !edit.insert(runes) {
		a.note = "文本过长，请作为文件添加"
		return
	}
	a.compose.moving = false
	if a.compose.path != nil {
		a.completePath()
	}
}

func (a *app) clipboard() {
	if a.compose.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(a.ctx)
	a.compose.cancel = cancel
	generation := a.compose.generation
	a.note = "正在读取剪贴板…"
	go func() {
		paths, png, text, err := readClipboard(ctx)
		select {
		case a.clip <- clipResult{generation, paths, png, text, err}:
		case <-ctx.Done():
		}
	}()
}
func (a *app) applyClip(c clipResult) {
	if c.generation != a.compose.generation || a.compose.cancel == nil {
		return
	}
	a.compose.cancel()
	a.compose.cancel = nil
	a.note = ""
	if c.err != nil {
		a.note = c.err.Error()
		return
	}
	if a.contestPasteTarget() {
		if c.text == "" {
			a.note = "请粘贴配置文本"
			return
		}
		a.pasteContest(c.text)
		return
	}
	if a.form != "chat" {
		return
	}
	if c.text != "" {
		a.insertPaste(c.text)
		return
	}
	a.attach(c.paths, c.png)
}

func readLocalFile(path string, left int64) ([]byte, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New("请选择普通文件")
	}
	if st.Size() > left {
		return nil, errors.New("附件总大小超过 128 MiB")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, left+1))
	if int64(len(data)) > left {
		return nil, errors.New("附件总大小超过 128 MiB")
	}
	return data, err
}

func (a *app) attach(paths []string, png []byte) {
	c := &a.compose
	list := slices.Clone(c.files)
	left := int64(project.MaxUploadBytes)
	used := map[string]bool{}
	for _, f := range list {
		left -= int64(len(f.Data))
		used[strings.ToLower(f.Name)] = true
	}
	if len(png) > 0 {
		paths = append(paths, "")
	}
	if len(paths)+len(list) > project.MaxFiles {
		a.note = "最多添加 128 个附件"
		return
	}
	for _, p := range paths {
		name := filepath.Base(p)
		var data []byte
		if p == "" {
			data = png
			for i := 1; ; i++ {
				name = fmt.Sprintf("image-%03d.png", i)
				if !used[name] {
					break
				}
			}
		} else {
			if used[strings.ToLower(name)] {
				a.note = "已有同名附件 " + name
				return
			}
			var err error
			data, err = readLocalFile(p, left)
			if err != nil {
				a.note = err.Error()
				return
			}
		}
		left -= int64(len(data))
		if left < 0 {
			a.note = "附件总大小超过 128 MiB"
			return
		}
		list = append(list, project.Upload{Name: name, Data: data})
		used[strings.ToLower(name)] = true
	}
	c.files = list
	c.index = len(list) - 1
	c.path = nil
	c.matches = nil
	a.note = ""
}

func (a *app) completePath() {
	c := &a.compose
	c.pick = 0
	c.matches = nil
	raw := string(c.path.text)
	path := localPath(raw)
	if raw != "" && path == "" {
		return
	}
	dir, base := filepath.Split(path)
	readDir := dir
	if readDir == "" {
		readDir = "."
	}
	entries, err := os.ReadDir(readDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !strings.HasPrefix(strings.ToLower(entry.Name()), strings.ToLower(base)) {
			continue
		}
		next := filepath.Join(dir, entry.Name())
		if entry.IsDir() {
			next += string(filepath.Separator)
		} else if !entry.Type().IsRegular() {
			continue
		}
		c.matches = append(c.matches, next)
		if len(c.matches) >= 256 {
			break
		}
	}
}

func (a *app) attachmentKey(e *tcell.EventKey) bool {
	c := &a.compose
	k := e.Key()
	if c.cancel != nil {
		if k == tcell.KeyEscape {
			c.cancel()
			c.cancel = nil
			c.generation++
		}
		return true
	}
	if c.path != nil {
		switch k {
		case tcell.KeyEscape:
			c.path = nil
			c.matches = nil
		case tcell.KeyUp:
			c.pick = max(0, c.pick-1)
		case tcell.KeyDown:
			c.pick = max(0, min(len(c.matches)-1, c.pick+1))
		case tcell.KeyTab, tcell.KeyEnter:
			selected := localPath(string(c.path.text))
			if len(c.matches) > 0 {
				selected = c.matches[c.pick]
			}
			if selected == "" {
				a.note = "未找到文件"
				return true
			}
			if k == tcell.KeyEnter && existingFile(selected) != "" {
				a.attach([]string{selected}, nil)
				return true
			}
			if st, err := os.Stat(selected); err == nil && st.IsDir() {
				selected = filepath.Clean(selected) + string(filepath.Separator)
				if selected == string(filepath.Separator)+string(filepath.Separator) {
					selected = string(filepath.Separator)
				}
			}
			c.path.replace(0, len(c.path.text), []rune(selected))
			a.completePath()
		default:
			c.path.edit(e, false)
			a.completePath()
		}
		return true
	}
	switch {
	case k == tcell.KeyCtrlG || k == tcell.KeyCtrlV:
		a.clipboard()
	case k == tcell.KeyRune && e.Rune() == '@' && (a.draft.pos == 0 || unicode.IsSpace(a.draft.text[a.draft.pos-1])):
		c.path = &editor{}
		a.completePath()
	case k == tcell.KeyTab && len(c.files) > 0:
		c.index = (c.index + 1) % len(c.files)
	case k == tcell.KeyCtrlX && len(c.files) > 0:
		c.files = slices.Delete(c.files, c.index, c.index+1)
		c.index = max(0, min(c.index, len(c.files)-1))
	default:
		return false
	}
	return true
}

func (a *app) composeHeight() int {
	if a.compose.path != nil {
		return 6
	}
	if len(a.compose.files) > 0 {
		return 2
	}
	return 0
}
func (a *app) drawComposer(x, w, y int) {
	c := &a.compose
	if c.path != nil {
		a.fill(x, y, w, 6, panel)
		a.put(x+1, y, 2, "@", mint, panel, true)
		draft := a.draft
		a.draft = *c.path
		a.input(x+3, y, w-4)
		a.draft = draft
		first := max(0, c.pick-4)
		for i := first; i < min(first+5, len(c.matches)); i++ {
			bg := panel
			if i == c.pick {
				bg = active
			}
			a.fill(x, y+1+i-first, w, 1, bg)
			a.put(x+2, y+1+i-first, w-3, c.matches[i], white, bg, false)
		}
		return
	}
	if len(c.files) == 0 {
		return
	}
	f := c.files[c.index]
	kind := "文件"
	if f.Image() {
		kind = "图片"
	}
	a.fill(x, y, w, 2, panel)
	a.put(x+1, y, w-2, fmt.Sprintf("%s %d/%d   %s", kind, c.index+1, len(c.files), f.Name), mint, panel, true)
	a.put(x+1, y+1, w-2, fmt.Sprintf("%.1f KiB   Tab 切换   Ctrl+X 移除", float64(len(f.Data))/1024), text, panel, false)
}
