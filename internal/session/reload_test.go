package session

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLastLoaded(t *testing.T) {
	p := filepath.Join(t.TempDir(), "retroarch.log")
	os.WriteFile(p, []byte(strings.Join([]string{
		`[INFO] [Core] Using content: "/g/c64/First.d64".`,
		`[INFO] [Core] Loading dynamic libretro core from: "/r/vice_x64sc_libretro.so".`,
		`[INFO] [Core] Using content: "/g/c64/GEOS "quoted".D64".`,
		`[INFO] [Core] Loading dynamic libretro core from: "/r/vice_x64sc_libretro.so".`,
		`[INFO] [Content] CRC32: 0x5e43e428.`,
	}, "\n")+"\n"), 0o644)
	core, content := LastLoaded(p)
	if core != "/r/vice_x64sc_libretro.so" || content != `/g/c64/GEOS "quoted".D64` {
		t.Fatalf("got %q %q", core, content)
	}
	if c, g := LastLoaded(filepath.Join(t.TempDir(), "none")); c != "" || g != "" {
		t.Fatalf("no log: %q %q", c, g)
	}
}

// Restart stops Main and starts it with the new command line, not counted as a crash.
func TestSuperviseRestart(t *testing.T) {
	d := t.TempDir()
	first, second := filepath.Join(d, "first"), filepath.Join(d, "second")
	p := Plan{Main: Proc{Name: "m", Argv: []string{"/bin/sh", "-c", "trap 'exit 1' TERM; touch " + first + "; sleep 30 & wait"}}}
	s := &Supervisor{Grace: 2 * time.Second, MaxRestarts: 1, RestartWait: time.Hour}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, p) }()
	wait := func(f string) {
		for i := 0; i < 250; i++ {
			if _, err := os.Stat(f); err == nil {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("%s never started", filepath.Base(f))
	}
	wait(first)
	for i := 0; i < 3; i++ { // more restarts than MaxRestarts: none is a crash
		os.Remove(second)
		s.Restart([]string{"/bin/sh", "-c", "trap 'exit 1' TERM; touch " + second + "; sleep 30 & wait"})
		wait(second)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("did not stop")
	}
}

// The C64's override frees Enter and Right Shift, which RetroArch's light gun takes by default.
func TestKeyboardOverrideFreesLightGunKeys(t *testing.T) {
	o := KeyboardOverride()
	for _, k := range []string{"input_player1_gun_start", "input_player1_gun_select", "input_player1_start"} {
		if !strings.Contains(o, k+` = "nul"`) {
			t.Errorf("%s is not unbound", k)
		}
	}
}

// A crash after a Restart starts Main with its first command line again (RetroArch's menu), not the
// game the Restart gave; and a Restart while Main waits after a crash is used by the next start.
func TestSuperviseCrashAfterRestart(t *testing.T) {
	d := t.TempDir()
	mark := func(n string) string { return filepath.Join(d, n) }
	argv := func(n string) []string {
		return []string{"/bin/sh", "-c", "trap 'exit 1' TERM; touch " + mark(n) + "; sleep 30 & wait"}
	}
	crash := func(n string) []string { return []string{"/bin/sh", "-c", "touch " + mark(n) + "; exit 1"} }
	wait := func(f string) {
		t.Helper()
		for i := 0; i < 250; i++ {
			if _, err := os.Stat(mark(f)); err == nil {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("%s never started", f)
	}
	p := Plan{Main: Proc{Name: "m", Argv: argv("first")}}
	s := &Supervisor{Grace: 2 * time.Second, MaxRestarts: 5, RestartWait: 300 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, p) }()
	wait("first")
	os.Remove(mark("first"))
	s.Restart(crash("game")) // the restarted game crashes at once
	wait("game")
	wait("first") // the crash restart is the first command line
	// A Restart during the wait after a crash: the next start is its game.
	os.Remove(mark("first"))
	s.Restart(crash("game2"))
	wait("game2")
	s.Restart(argv("game3")) // lands in the wait after game2's crash
	wait("game3")
	if _, err := os.Stat(mark("first")); err == nil {
		t.Error("the wait's Restart was lost: the first command line started")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("did not stop")
	}
}
