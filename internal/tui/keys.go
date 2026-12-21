package tui

import (
	"os"
	"runtime"

	"github.com/gdamore/tcell/v2"
)

func terminalScreen() (tcell.Screen, error) {
	if runtime.GOOS == "windows" {
		return tcell.NewScreen()
	}
	base, err := tcell.LookupTerminfo(os.Getenv("TERM"))
	if err != nil {
		return nil, err
	}
	// tcell v2.8 has no modified Enter entry. Reserve two unused function
	// keys on a private copy so its parser handles split escape sequences.
	ti := *base
	// Windows Terminal can use the last SGR colors for IME preedit. Restore
	// normal attributes after tcell paints a frame, before showing the caret.
	// tcell invalidates its style cache at the start of the next frame.
	if ti.ShowCursor != "" {
		ti.ShowCursor = ti.AttrOff + ti.ShowCursor
	}
	ti.KeyF63 = "\x1b[13;5u"    // CSI-u
	ti.KeyF64 = "\x1b[27;5;13~" // xterm modifyOtherKeys
	return tcell.NewTerminfoScreenFromTtyTerminfo(nil, &ti)
}

func terminalKey(e *tcell.EventKey) *tcell.EventKey {
	if runtime.GOOS == "windows" {
		return e
	}
	switch e.Key() {
	case tcell.KeyF63, tcell.KeyF64:
		return tcell.NewEventKey(tcell.KeyEnter, '\r', tcell.ModCtrl)
	case tcell.KeyLF:
		// Legacy Windows Terminal sends CR for Enter, LF for Ctrl+Enter.
		// LF cannot be distinguished from Ctrl+J on that wire.
		if os.Getenv("WT_SESSION") != "" || os.Getenv("WSL_INTEROP") != "" || os.Getenv("WSL_DISTRO_NAME") != "" {
			return tcell.NewEventKey(tcell.KeyEnter, '\r', tcell.ModCtrl)
		}
	}
	return e
}
