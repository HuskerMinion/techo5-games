package addon

import (
	"testing"
	"time"
)

// A second C64 game in one RetroArch start reloads it with that game; other systems, and the first
// C64 game, do not.
func TestSecondC64GameReloads(t *testing.T) {
	a := &App{}
	got := make(chan string, 4)
	a.setReload(func(label string) error { got <- label; return nil })
	a.setStdinForTest()
	for _, l := range []string{
		"GET_STATUS PLAYING commodore_c64,Cave Runner,crc32=1234", // the first C64 game
		"GET_STATUS PLAYING commodore_c64,Cave Runner,crc32=1234", // still it
		"GET_STATUS PAUSED commodore_c64,Cave Runner,crc32=1234",  // the menu over it
		"GET_STATUS CONTENTLESS",
		"GET_STATUS PLAYING game_boy_advance,Space, Homebrew,crc32=1",
		"GET_STATUS PLAYING game_boy_advance,Other,crc32=2",
	} {
		a.line(l)
	}
	select {
	case l := <-got:
		t.Fatalf("reloaded for %q", l)
	case <-time.After(50 * time.Millisecond):
	}
	a.line("GET_STATUS PLAYING commodore_c64,GEOS, the disk,crc32=5e43e428")
	select {
	case l := <-got:
		if l != "GEOS, the disk" {
			t.Fatalf("label %q", l)
		}
	case <-time.After(time.Second):
		t.Fatal("no reload for the second C64 game")
	}
	// The new start counts afresh: its game is the first.
	a.setStdinForTest()
	a.line("GET_STATUS PLAYING commodore_c64,GEOS, the disk,crc32=5e43e428")
	select {
	case l := <-got:
		t.Fatalf("reloaded again for %q", l)
	case <-time.After(50 * time.Millisecond):
	}
	if !reloadSystems["nintendo_64"] {
		t.Fatal("N64 is reloaded too")
	}
}

// setStdinForTest is what a RetroArch start resets, without starting the status watch.
func (a *App) setStdinForTest() {
	a.mu.Lock()
	a.content, a.statusSeen = "", false
	a.loaded = map[string]int{}
	a.mu.Unlock()
}
