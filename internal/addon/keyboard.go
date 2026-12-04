package addon

import (
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/HuskerMinion/techo5-games/internal/pad"
)

// The C64 has an on-screen keyboard of its own (VICE's, toggled by Select). While it is up the pad
// shrinks to Select and Menu (RetroArch's second overlay), and a finger anywhere else presses the key
// under it: the add-on moves and clicks a virtual pointer in the game's display (vpointer), which
// RetroArch hands the core as its pointer.

// keyboardSystems are the systems whose core shows a keyboard on Select.
var keyboardSystems = map[string]bool{"commodore_c64": true}

const (
	cmdStatus      = "GET_STATUS"
	cmdOverlayNext = "OVERLAY_NEXT"
)

// line takes a line RetroArch wrote: the answer to GET_STATUS, asked when Select goes down, says
// whether the game running has a keyboard to show. It is also asked every statusEvery (controls.go):
// a game loaded or closed reloads RetroArch's overlays, back on the first.
func (a *App) line(s string) {
	rest, ok := strings.CutPrefix(s, cmdStatus+" ")
	if !ok {
		return
	}
	system, content, playing := "", "", false
	if state, info, ok := strings.Cut(rest, " "); ok && (state == "PLAYING" || state == "PAUSED") {
		playing = state == "PLAYING" // paused, as in RetroArch's menu, Select does not reach the core
		system, _, _ = strings.Cut(info, ",")
		content = info
	}
	a.mu.Lock()
	if content != "" && content != a.content {
		a.gameLoadedLocked(system, content)
	}
	if a.statusSeen && content != a.content {
		a.content = content
		a.askedStatus = false
		a.contentChangedLocked()
		a.mu.Unlock()
		return
	}
	a.content, a.statusSeen = content, true
	asked := a.askedStatus
	a.askedStatus = false
	flip := false
	switch {
	case asked && playing && keyboardSystems[system]:
		flip = true // Select showed or hid the keyboard
	case system == "" && a.kbd:
		flip = true // the game closed with the keyboard up
	}
	if flip {
		a.setKeyboardLocked(!a.kbd)
	}
	a.mu.Unlock()
	if flip {
		a.syncControls()
	}
}

// setKeyboardLocked turns keyboard mode on or off, letting go of the pointer. a.mu is held.
func (a *App) setKeyboardLocked(on bool) {
	a.kbd = on
	if a.ptrFinger >= 0 {
		a.pointerLocked("u\n")
		a.ptrFinger = -1
	}
	slog.Info("games: on-screen keyboard", "up", on)
}

// pointerTouch handles a touch while the keyboard is up; handled is false for one the pad takes.
// a.mu is held.
func (a *App) pointerTouch(id int, t PanelTouch) (handled bool) {
	if a.ptrFinger == id {
		switch t.Phase {
		case "move":
			a.pointerLocked(a.moveTo(t))
		default: // up, cancel
			a.pointerLocked(a.moveTo(t) + "u\n")
			a.ptrFinger = -1
		}
		return true
	}
	if t.Phase != "down" || len(pad.HitIn(pad.KeyboardLayout, t.X, t.Y, a.w, a.h)) > 0 {
		return false
	}
	if a.ptrFinger >= 0 {
		return true // one finger at a time on the keyboard
	}
	a.ptrFinger = id
	a.pointerLocked(a.moveTo(t) + "d\n")
	return true
}

func (a *App) moveTo(t PanelTouch) string {
	x := min(max(t.X, 0), a.w-1)
	y := min(max(t.Y, 0), a.h-1)
	return fmt.Sprintf("m %d %d %d %d\n", x, y, a.w, a.h)
}

// pointerLocked sends lines to vpointer, starting it if it is not running. a.mu is held.
func (a *App) pointerLocked(lines string) {
	if a.Pointer == nil {
		return
	}
	if a.ptr == nil {
		w, err := a.Pointer()
		if err != nil {
			slog.Warn("games: no pointer for the keyboard", "err", err)
			return
		}
		a.ptr = w
	}
	if _, err := io.WriteString(a.ptr, lines); err != nil {
		a.ptr.Close()
		a.ptr = nil
	}
}

// closePointerLocked stops vpointer. a.mu is held.
func (a *App) closePointerLocked() {
	if a.ptr != nil {
		a.ptr.Close()
		a.ptr = nil
	}
	a.ptrFinger = -1
	a.kbd = false
	a.askedStatus = false
}
