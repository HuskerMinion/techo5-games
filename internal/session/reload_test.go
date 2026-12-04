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
