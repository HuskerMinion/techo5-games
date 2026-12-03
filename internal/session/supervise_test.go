package session

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// These run /bin/sh and /bin/true only: short, no loops.
func TestSuperviseGivesUpAfterCrashes(t *testing.T) {
	d := t.TempDir()
	p := Plan{Dirs: []string{filepath.Join(d, "run")}, Main: Proc{Name: "m", Argv: []string{"/bin/sh", "-c", "exit 1"}}}
	s := &Supervisor{MaxRestarts: 2, RestartWait: time.Millisecond, Grace: time.Second}
	if err := s.Run(context.Background(), p); err == nil {
		t.Fatal("want give-up error")
	}
}

func TestSuperviseStopsOnCancel(t *testing.T) {
	d := t.TempDir()
	marker := filepath.Join(d, "up")
	p := Plan{Main: Proc{Name: "m", Argv: []string{"/bin/sh", "-c", "trap 'exit 0' TERM; touch " + marker + "; sleep 30 & wait"}}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- (&Supervisor{Grace: 2 * time.Second}).Run(ctx, p) }()
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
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

// A Main with Stdin reads what OnStdin's writer sends.
func TestSuperviseStdinPipe(t *testing.T) {
	d := t.TempDir()
	out := filepath.Join(d, "got")
	p := Plan{Main: Proc{Name: "m", Argv: []string{"/bin/sh", "-c", `read l; echo "$l" > ` + out}, Stdin: true}}
	s := &Supervisor{Grace: 2 * time.Second, MaxRestarts: 0, RestartWait: time.Millisecond,
		OnStdin: func(w io.WriteCloser) { w.Write([]byte("QUIT\n")); w.Close() }}
	s.Run(context.Background(), p)
	if b, err := os.ReadFile(out); err != nil || string(b) != "QUIT\n" {
		t.Fatalf("got %q %v", b, err)
	}
}

// Remove goes before the start; a Fresh folder starts empty and is gone once the session ends.
func TestSuperviseFreshAndRemove(t *testing.T) {
	d := t.TempDir()
	stale, fresh := filepath.Join(d, "stale"), filepath.Join(d, "fresh")
	for _, f := range []string{filepath.Join(stale, "x"), filepath.Join(fresh, "left")} {
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	seen := filepath.Join(d, "seen")
	p := Plan{
		Remove: []string{stale},
		Fresh:  []string{fresh},
		Main:   Proc{Name: "m", Argv: []string{"/bin/sh", "-c", "ls -A " + fresh + " > " + seen + "; test ! -e " + stale + " || echo stale >> " + seen + "; exit 1"}},
	}
	s := &Supervisor{MaxRestarts: 0, RestartWait: time.Millisecond, Grace: time.Second}
	s.Run(context.Background(), p)
	if b, err := os.ReadFile(seen); err != nil || len(b) != 0 {
		t.Fatalf("at start: %q %v (want an empty fresh folder and no stale one)", b, err)
	}
	if _, err := os.Stat(fresh); !os.IsNotExist(err) {
		t.Fatalf("fresh folder after the session: %v", err)
	}
}

func TestLineWriter(t *testing.T) {
	var out strings.Builder
	var lines []string
	w := &lineWriter{out: &out, fn: func(s string) { lines = append(lines, s) }}
	w.Write([]byte("GET_STA"))
	w.Write([]byte("TUS CONTENTLESS\nVERSION\n1.22"))
	// Status answers are not copied to the log; other lines are, once whole.
	if !slices.Equal(lines, []string{"GET_STATUS CONTENTLESS", "VERSION"}) || out.String() != "VERSION\n" {
		t.Fatalf("lines %q out %q", lines, out.String())
	}
}

// RetroArch ends "GET_STATUS CONTENTLESS" with no newline: each answer is still a line, and the status
// answers are not copied to the log.
func TestLineWriterStatus(t *testing.T) {
	var out strings.Builder
	var got []string
	l := &lineWriter{out: &out, fn: func(s string) { got = append(got, s) }}
	l.Write([]byte("GET_STATUS CONTENTLESS"))
	l.Write([]byte("GET_STATUS CONTENTLESSGET_STATUS PLAYING nes,Game,crc32=1\nhello\nGET_STATUS CONTENTLESS"))
	want := []string{"GET_STATUS CONTENTLESS", "GET_STATUS CONTENTLESS", "GET_STATUS PLAYING nes,Game,crc32=1", "hello", "GET_STATUS CONTENTLESS"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
	if out.String() != "hello\n" {
		t.Fatalf("log got %q", out.String())
	}
}
