package addon

import (
	"log/slog"
	"strings"
)

// The C64 and N64 cores set themselves up only on their first game: they expect their memory back as
// new when RetroArch unloads them, and the Shows' C library (musl) never unloads a library. A second
// game in the same RetroArch was not even attached to the C64's drive. So on a second game of one of
// those, RetroArch is started again with that game, as a fresh process.

// reloadSystems are the systems (GET_STATUS's system ids) whose core works only for its first game.
var reloadSystems = map[string]bool{"commodore_c64": true, "nintendo_64": true}

// setReload takes a run's reload (Hooks.Reload).
func (a *App) setReload(reload func(label string) error) {
	a.mu.Lock()
	a.reload = reload
	a.mu.Unlock()
}

// gameLoadedLocked counts a game RetroArch says is running (info: "system,label,crc32=..."), and
// reloads RetroArch with it when its core has run a game before in this start. a.mu is held.
func (a *App) gameLoadedLocked(system, info string) {
	if !reloadSystems[system] {
		return
	}
	if a.loaded == nil {
		a.loaded = map[string]int{}
	}
	a.loaded[system]++
	if a.loaded[system] < 2 || a.reload == nil {
		return
	}
	label := strings.TrimPrefix(info, system+",")
	if i := strings.LastIndex(label, ",crc32="); i >= 0 {
		label = label[:i]
	}
	reload := a.reload
	go func() {
		if err := reload(label); err != nil {
			slog.Warn("games: RetroArch was not started again for the game", "system", system, "err", err)
			return
		}
		slog.Info("games: RetroArch started again for the game", "system", system)
	}()
}
