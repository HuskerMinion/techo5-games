package main

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/HuskerMinion/techo5-games/internal/addon"
	"github.com/HuskerMinion/techo5/echod/pkg/addonapi"
)

// Against TECHO5's fake daemon (techo5-addon-fake -library games=DIR -- this test binary): runs only
// when the fake started it. DIR holds gba/Space.gba.
func TestLibraryAgainstFake(t *testing.T) {
	if os.Getenv("GAMES_FAKE_LIBRARY") == "" {
		t.Skip("not under techo5-addon-fake")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c, err := addonapi.Dial(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	svc := &addon.Service{App: &addon.App{}}
	go svc.Serve(ctx, c)
	for svc.API() == nil {
		time.Sleep(10 * time.Millisecond)
	}
	l := library{svc}
	if st, name := l.Status(ctx); st != "ok" {
		t.Fatalf("status %q %q", st, name)
	}
	top, _, err := l.List(ctx, "", "")
	if err != nil || len(top) != 1 || !top[0].Dir || top[0].Name != "gba" {
		t.Fatalf("list %+v %v", top, err)
	}
	p, err := l.Keep(ctx, "gba/Space.gba")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil || string(b) != "gba game" {
		t.Fatalf("kept copy %q: %q %v", p, b, err)
	}
	if err := l.Forget(ctx, "gba/Space.gba"); err != nil {
		t.Fatal(err)
	}
	t.Logf("kept at %s, forgotten", p)
}
