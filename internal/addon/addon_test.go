package addon

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/HuskerMinion/techo5-games/internal/pad"
	"github.com/HuskerMinion/techo5/echod/pkg/addonapi"
)

// fakePanel is TECHO5's screen: Take and Release are counted.
type fakePanel struct {
	mu             sync.Mutex
	takes, release int
	refuse         error
	inputs         []addonapi.PanelInput // lent with the screen
}

func (p *fakePanel) Take(context.Context) (Lease, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.refuse != nil {
		return Lease{}, p.refuse
	}
	p.takes++
	// A portrait panel turned to landscape: the visible display is 1280x800.
	return Lease{Width: 800, Height: 1280, Rotation: 270, AudioSocket: "/run/techo5-addons/techo5-games/audio.sock", Inputs: p.inputs}, nil
}

func (p *fakePanel) Release(context.Context) error {
	p.mu.Lock()
	p.release++
	p.mu.Unlock()
	return nil
}

func (p *fakePanel) counts() (int, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.takes, p.release
}

// fakeRemote keeps the messages sent to the network remote.
type fakeRemote struct {
	mu   sync.Mutex
	msgs [][]byte
}

func (r *fakeRemote) Send(m []byte) error {
	r.mu.Lock()
	r.msgs = append(r.msgs, m)
	r.mu.Unlock()
	return nil
}

// sent is the messages as "id:state".
func (r *fakeRemote) sent() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, m := range r.msgs {
		out = append(out, string(rune('0'+m[12]/10))+string(rune('0'+m[12]%10))+":"+string(rune('0'+m[16])))
	}
	return out
}

func (r *fakeRemote) reset() {
	r.mu.Lock()
	r.msgs = nil
	r.mu.Unlock()
}

type harness struct {
	panel   *fakePanel
	remote  *fakeRemote
	svc     *Service
	starts  chan string // the audio socket of each RetroArch start
	stdin   chan []string
	mu      sync.Mutex
	changes []string
	lines   []string
}

func init() {
	overlaySettle = 0
	statusEvery = time.Hour // the tests answer GET_STATUS themselves
	statusFirst = 0
}

func newHarness(t *testing.T) *harness {
	h := &harness{panel: &fakePanel{}, remote: &fakeRemote{}, starts: make(chan string, 4)}
	app := &App{
		Panel:  h.panel,
		Remote: h.remote,
		Run: func(ctx context.Context, lease Lease, hk Hooks) error {
			r, w := io.Pipe()
			go func() {
				sc := bufio.NewScanner(r)
				for sc.Scan() {
					h.mu.Lock()
					h.lines = append(h.lines, sc.Text())
					h.mu.Unlock()
				}
			}()
			hk.Stdin(w)
			h.starts <- lease.AudioSocket
			<-ctx.Done()
			w.Close()
			return nil
		},
		OnChange: func(showing bool) {
			h.mu.Lock()
			if showing {
				h.changes = append(h.changes, "on")
			} else {
				h.changes = append(h.changes, "off")
			}
			h.mu.Unlock()
		},
	}
	h.svc = &Service{App: app}
	t.Cleanup(app.Close)
	return h
}

func tctx(t *testing.T) context.Context {
	c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return c
}

func (h *harness) waitStart(t *testing.T) string {
	t.Helper()
	select {
	case s := <-h.starts:
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
			h.svc.App.mu.Lock()
			known := h.svc.App.overlayKnown
			h.svc.App.mu.Unlock()
			if known {
				break
			}
		}
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("RetroArch did not start")
		return ""
	}
}

// got is the stdin lines received, after a moment for the pipe to deliver them.
func (h *harness) got() []string {
	time.Sleep(50 * time.Millisecond)
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.lines...)
}

func TestCommandsOpenBackClose(t *testing.T) {
	h := newHarness(t)
	if ok, say := h.svc.Command(tctx(t), CmdBack, nil); ok || say != "The games aren't open." {
		t.Fatalf("back while closed: %v %q", ok, say)
	}
	ok, say := h.svc.Command(tctx(t), CmdOpen, nil)
	if !ok || say != "Opening the games." {
		t.Fatalf("open: %v %q", ok, say)
	}
	if s := h.waitStart(t); s == "" {
		t.Error("the lease's sound socket was not passed on")
	}
	if !h.svc.App.Showing() {
		t.Error("not showing")
	}
	// Open again: the same session, no second take.
	h.svc.Command(tctx(t), CmdOpen, nil)
	if takes, _ := h.panel.counts(); takes != 1 {
		t.Errorf("%d takes", takes)
	}
	if ok, _ := h.svc.Command(tctx(t), CmdBack, nil); !ok {
		t.Fatal("back")
	}
	if got := h.got(); !slices.Equal(got, []string{"MENU_TOGGLE"}) {
		t.Errorf("stdin: %q", got)
	}
	if ok, say := h.svc.Command(tctx(t), CmdClose, nil); !ok || say != "Closed." {
		t.Fatalf("close: %v %q", ok, say)
	}
	if takes, rel := h.panel.counts(); takes != 1 || rel != 1 {
		t.Errorf("takes %d releases %d", takes, rel)
	}
	if h.svc.App.Showing() {
		t.Error("still showing")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !slices.Equal(h.changes, []string{"on", "off"}) {
		t.Errorf("changes %v", h.changes)
	}
	if ok, _ := h.svc.Command(tctx(t), "nope", nil); ok {
		t.Error("an unknown command worked")
	}
}

func (h *harness) touch(t *testing.T, id int, phase string, x, y int) {
	t.Helper()
	if err := h.svc.App.touch(id, PanelTouch{Phase: phase, X: x, Y: y}); err != nil {
		t.Fatal(err)
	}
}

// px is a point of the 1280x800 visible display, from fractions.
func px(nx, ny float64) (int, int) { return int(nx * 1280), int(ny * 800) }

func TestTouchPressesButtons(t *testing.T) {
	h := newHarness(t)
	if err := h.svc.App.Touch(PanelTouch{Phase: "down", X: 1, Y: 1}); err != ErrNotShowing {
		t.Fatalf("touch while closed: %v", err)
	}
	h.svc.Command(tctx(t), CmdOpen, nil)
	h.waitStart(t)

	ax, ay := px(0.90, 0.66)
	bx, by := px(0.78, 0.78)
	// A move or up with no finger down is dropped.
	h.touch(t, 0, "move", ax, ay)
	h.touch(t, 0, "up", ax, ay)
	if len(h.remote.sent()) != 0 {
		t.Fatalf("sent %v", h.remote.sent())
	}
	// Down on A, a move inside A sends nothing more, a move to B releases A and presses B, up releases.
	h.touch(t, 0, "down", ax, ay)
	h.touch(t, 0, "move", ax+3, ay+3)
	h.touch(t, 0, "move", bx, by)
	h.touch(t, 0, "up", bx, by)
	want := []string{"08:1", "08:0", "00:1", "00:0"}
	if got := h.remote.sent(); !slices.Equal(got, want) {
		t.Errorf("got %v want %v", got, want)
	}

	// A D-pad diagonal presses two; cancel releases both; moving off every zone releases.
	h.remote.reset()
	dx, dy := px(0.14+0.11*0.625, 0.64-0.11)
	h.touch(t, 0, "down", dx, dy)
	h.touch(t, 0, "cancel", dx, dy)
	got := h.remote.sent()
	slices.Sort(got)
	if want := []string{"04:0", "04:1", "07:0", "07:1"}; !slices.Equal(got, want) {
		t.Errorf("diagonal: got %v want %v", got, want)
	}
	h.remote.reset()
	h.touch(t, 0, "down", ax, ay)
	h.touch(t, 0, "move", 640, 400)
	if got := h.remote.sent(); !slices.Equal(got, []string{"08:1", "08:0"}) {
		t.Errorf("off the pad: %v", got)
	}
}

// TECHO5's finger ids reach the pad: one finger holds Right while another taps A.
func TestFingerIDsFromTECHO5(t *testing.T) {
	h := newHarness(t)
	h.svc.Command(tctx(t), CmdOpen, nil)
	h.waitStart(t)
	rx, ry := px(0.14+0.15*0.625, 0.64)
	ax, ay := px(0.90, 0.66)
	for _, tc := range []PanelTouch{
		{ID: 0, Phase: "down", X: rx, Y: ry},
		{ID: 1, Phase: "down", X: ax, Y: ay},
		{ID: 1, Phase: "up", X: ax, Y: ay},
		{ID: 0, Phase: "up", X: rx, Y: ry},
	} {
		if err := h.svc.App.Touch(tc); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := h.remote.sent(), []string{"07:1", "08:1", "08:0", "07:0"}; !slices.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

// Two fingers on one button hold it until both let go.
func TestTwoFingersOneButton(t *testing.T) {
	h := newHarness(t)
	h.svc.Command(tctx(t), CmdOpen, nil)
	h.waitStart(t)
	ax, ay := px(0.90, 0.66)
	h.touch(t, 1, "down", ax, ay)
	h.touch(t, 2, "down", ax+2, ay)
	h.touch(t, 1, "up", ax, ay)
	if got := h.remote.sent(); !slices.Equal(got, []string{"08:1"}) {
		t.Fatalf("got %v", got)
	}
	h.touch(t, 2, "up", ax, ay)
	if got := h.remote.sent(); !slices.Equal(got, []string{"08:1", "08:0"}) {
		t.Fatalf("got %v", got)
	}
}

func TestMenuButtonTogglesTheMenu(t *testing.T) {
	h := newHarness(t)
	h.svc.Command(tctx(t), CmdOpen, nil)
	h.waitStart(t)
	mx, my := px(0.25, 0.05)
	h.touch(t, 0, "down", mx, my)
	h.touch(t, 0, "up", mx, my)
	if got := h.got(); !slices.Equal(got, []string{"MENU_TOGGLE"}) {
		t.Errorf("stdin: %q", got)
	}
	if len(h.remote.sent()) != 0 {
		t.Errorf("udp: %v", h.remote.sent())
	}
}

func TestRefusedScreen(t *testing.T) {
	h := newHarness(t)
	h.panel.refuse = &addonapi.Error{Code: addonapi.CodeDenied, Message: "no"}
	if ok, say := h.svc.Command(tctx(t), CmdOpen, nil); ok || say != "The screen isn't free right now." {
		t.Errorf("%v %q", ok, say)
	}
	if h.svc.App.Showing() {
		t.Error("showing")
	}
}

// A command said to the device comes while its voice turn has the screen: it is answered at once,
// and the screen is taken when the turn is over. Another add-on holding it is "not free".
func TestVoiceTurnThenOpen(t *testing.T) {
	VoiceRetry = 10 * time.Millisecond
	t.Cleanup(func() { VoiceRetry = 300 * time.Millisecond })
	h := newHarness(t)
	h.panel.mu.Lock()
	h.panel.refuse = &addonapi.Error{Code: addonapi.CodeBusy, Message: "the screen is busy (voice)"}
	h.panel.mu.Unlock()
	if ok, say := h.svc.Command(tctx(t), CmdOpen, nil); !ok || say != "Opening the games." {
		t.Fatalf("%v %q", ok, say)
	}
	time.Sleep(50 * time.Millisecond)
	h.panel.mu.Lock()
	h.panel.refuse = nil
	h.panel.mu.Unlock()
	h.waitStart(t)

	h2 := newHarness(t)
	h2.panel.refuse = &addonapi.Error{Code: addonapi.CodeBusy, Message: "another add-on is holding the screen"}
	if ok, say := h2.svc.Command(tctx(t), CmdOpen, nil); ok || say != "The screen isn't free right now." {
		t.Errorf("%v %q", ok, say)
	}
}

func TestMessageIsRetroArchs(t *testing.T) {
	if len(pad.Message(pad.A, true)) != 20 {
		t.Error("size")
	}
}

type fakeUploads struct {
	code  string
	until time.Time
}

func (f *fakeUploads) Open(d time.Duration) string {
	f.code, f.until = "4821", time.Now().Add(d)
	return f.code
}
func (f *fakeUploads) Close() { f.code = "" }
func (f *fakeUploads) State() (string, time.Time, bool) {
	return f.code, f.until, f.code != ""
}

// The tile page offers Add games, then shows the address and code while the page is open.
func TestTileUploads(t *testing.T) {
	up := &fakeUploads{}
	s := &Service{Uploads: up, Address: func() string { return "http://192.0.2.7:32520" }}
	words := func() string {
		b, _ := json.Marshal(s.tileBlocks())
		return string(b)
	}
	if w := words(); !strings.Contains(w, buttonUpload) || strings.Contains(w, "4821") {
		t.Fatalf("closed tile: %s", w)
	}
	s.tapped(context.Background(), buttonUpload)
	if w := words(); !strings.Contains(w, "4821") || !strings.Contains(w, "http://192.0.2.7:32520") || !strings.Contains(w, buttonUploadClose) {
		t.Fatalf("open tile: %s", w)
	}
	s.tapped(context.Background(), buttonUploadClose)
	if _, _, ok := up.State(); ok {
		t.Fatal("still open")
	}
}

// pointerLog is a fake vpointer: what it was sent.
type pointerLog struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (p *pointerLog) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.buf.Write(b)
}
func (p *pointerLog) Close() error { return nil }
func (p *pointerLog) String() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.buf.String()
}

// Select on the C64 brings up its keyboard: the overlay switches, a tap on the keyboard clicks the
// pointer there, and Select still works; Select again puts the pad back.
func TestC64Keyboard(t *testing.T) {
	h := newHarness(t)
	ptr := &pointerLog{}
	h.svc.App.Pointer = func() (io.WriteCloser, error) { return ptr, nil }
	h.svc.Command(tctx(t), CmdOpen, nil)
	h.waitStart(t)
	sx, sy := px(0.43, 0.07)
	dx, dy := px(0.14, 0.75) // under the D-pad, where RUN/STOP is

	h.touch(t, 0, "down", sx, sy)
	h.touch(t, 0, "up", sx, sy)
	if got := h.got(); !slices.Equal(got, []string{cmdStatus}) {
		t.Fatalf("select asked %v", got)
	}
	h.svc.App.line("GET_STATUS PLAYING commodore_c64,Cave Runner,crc32=1234")
	if got := h.got(); !slices.Equal(got, []string{cmdStatus, cmdOverlayNext}) {
		t.Fatalf("keyboard up: %v", got)
	}

	h.remote.reset()
	h.touch(t, 3, "down", dx, dy)
	h.touch(t, 3, "up", dx, dy)
	if want := fmt.Sprintf("m %d %d 1280 800\nd\nm %d %d 1280 800\nu\n", dx, dy, dx, dy); ptr.String() != want {
		t.Fatalf("pointer got %q want %q", ptr.String(), want)
	}
	if got := h.remote.sent(); len(got) != 0 {
		t.Fatalf("the pad pressed %v under the keyboard", got)
	}

	// Select again: the keyboard goes, the D-pad is back.
	h.touch(t, 0, "down", sx, sy)
	h.touch(t, 0, "up", sx, sy)
	h.svc.App.line("GET_STATUS PLAYING commodore_c64,Cave Runner,crc32=1234")
	// Keyboard back to the pad is two steps round the three overlays (through the empty one).
	if got := h.got(); !slices.Equal(got, []string{cmdStatus, cmdOverlayNext, cmdStatus, cmdOverlayNext, cmdOverlayNext}) {
		t.Fatalf("keyboard down: %v", got)
	}
	h.remote.reset()
	h.touch(t, 0, "down", dx, dy)
	h.touch(t, 0, "up", dx, dy)
	if got := h.remote.sent(); len(got) != 2 {
		t.Fatalf("D-pad after the keyboard: %v", got)
	}
}

// Select on a game with no keyboard leaves the pad alone.
func TestSelectWithoutKeyboard(t *testing.T) {
	h := newHarness(t)
	h.svc.Command(tctx(t), CmdOpen, nil)
	h.waitStart(t)
	sx, sy := px(0.43, 0.07)
	h.touch(t, 0, "down", sx, sy)
	h.svc.App.line("GET_STATUS PLAYING game_boy_advance,Space Homebrew,crc32=1")
	if got := h.got(); !slices.Equal(got, []string{cmdStatus}) {
		t.Fatalf("got %v", got)
	}
}

// A lent game pad hides the on-screen controls: the empty overlay shows and touches press nothing;
// when the pad goes they come back. The tile page's switch hides them too.
func TestControlsHide(t *testing.T) {
	isGamepad = func(path string) bool { return path == "/dev/input/event5" }
	t.Cleanup(func() { isGamepad = func(string) bool { return false } })
	h := newHarness(t)
	h.panel.inputs = []addonapi.PanelInput{{Path: "/dev/input/event5", Name: "Pad", Kind: "gamepad"}}
	h.svc.Command(tctx(t), CmdOpen, nil)
	h.waitStart(t)
	waitGot := func(want ...string) {
		t.Helper()
		for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
			if slices.Equal(h.got(), want) {
				return
			}
		}
		t.Fatalf("got %v want %v", h.got(), want)
	}
	waitGot(cmdOverlayNext, cmdOverlayNext) // pad -> keyboard -> none
	ax, ay := px(0.90, 0.66)
	h.touch(t, 0, "down", ax, ay)
	h.touch(t, 0, "up", ax, ay)
	if got := h.remote.sent(); len(got) != 0 {
		t.Fatalf("hidden controls pressed %v", got)
	}
	h.svc.App.SetInputs(nil)
	waitGot(cmdOverlayNext, cmdOverlayNext, cmdOverlayNext) // none -> pad
	h.touch(t, 0, "down", ax, ay)
	h.touch(t, 0, "up", ax, ay)
	if got := h.remote.sent(); len(got) != 2 {
		t.Fatalf("shown controls sent %v", got)
	}
	h.svc.tapped(tctx(t), buttonControls)
	waitGot(cmdOverlayNext, cmdOverlayNext, cmdOverlayNext, cmdOverlayNext, cmdOverlayNext)
	if !h.svc.App.ControlsHidden() {
		t.Fatal("the switch did not hide them")
	}
	// A game loads: RetroArch reloads its overlays (the pad shows again), so the add-on hides it again.
	h.svc.App.line("GET_STATUS CONTENTLESS")
	h.svc.App.line("GET_STATUS PLAYING commodore_c64,Cave Runner,crc32=1234")
	waitGot(cmdOverlayNext, cmdOverlayNext, cmdOverlayNext, cmdOverlayNext, cmdOverlayNext, cmdOverlayNext, cmdOverlayNext)
}

// With the controls hidden the overlay config is rewritten with the empty overlay first, so a game
// that loads (RetroArch reloads its overlays, on a slow board long after the game) comes up with them
// hidden and no switch is needed; shown again, the pad goes first again.
func TestControlsHiddenAcrossLoad(t *testing.T) {
	isGamepad = func(path string) bool { return path == "/dev/input/event5" }
	t.Cleanup(func() { isGamepad = func(string) bool { return false } })
	h := newHarness(t)
	var mu sync.Mutex
	var firsts []int
	h.svc.App.Overlays = func(first int) error {
		mu.Lock()
		firsts = append(firsts, first)
		mu.Unlock()
		return nil
	}
	gotFirsts := func() []int {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(firsts)
	}
	h.panel.inputs = []addonapi.PanelInput{{Path: "/dev/input/event5", Name: "Pad", Kind: "gamepad"}}
	h.svc.Command(tctx(t), CmdOpen, nil)
	h.waitStart(t)
	waitGot := func(want ...string) {
		t.Helper()
		for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
			if slices.Equal(h.got(), want) {
				return
			}
		}
		t.Fatalf("got %v want %v", h.got(), want)
	}
	waitGot(cmdOverlayNext, cmdOverlayNext) // pad -> keyboard -> none
	if got := gotFirsts(); !slices.Equal(got, []int{overlayNone}) {
		t.Fatalf("overlay config firsts %v", got)
	}
	h.svc.App.line("GET_STATUS CONTENTLESS")
	h.svc.App.line("GET_STATUS PLAYING commodore_c64,Cave Runner,crc32=1234")
	time.Sleep(3 * overlaySettle)
	if got := h.got(); !slices.Equal(got, []string{cmdOverlayNext, cmdOverlayNext}) {
		t.Fatalf("a load switched the overlay: %v", got)
	}
	h.svc.App.SetInputs(nil)
	waitGot(cmdOverlayNext, cmdOverlayNext, cmdOverlayNext) // none -> pad
	if got := gotFirsts(); !slices.Equal(got, []int{overlayNone, overlayPad}) {
		t.Fatalf("overlay config firsts %v", got)
	}
}

func TestKeyBit(t *testing.T) {
	pad64 := "3fff000000000000 0 0 0 0" // BTN_SOUTH.. on a 64-bit kernel
	if !keyBit(pad64, 0x130) || keyBit(pad64, 0x110) {
		t.Error("64-bit mask")
	}
	pad32 := "3fff0000 0 0 0 0 0 0 0 0 0" // the same on a 32-bit kernel
	if !keyBit(pad32, 0x130) || keyBit(pad32, 0x120) {
		t.Error("32-bit mask")
	}
	mouse := "1f0000 0 0 0 0 0 0 0 0" // BTN_LEFT..
	if keyBit(mouse, 0x130) || !keyBit(mouse, 0x110) {
		t.Error("mouse mask")
	}
}

// Select while RetroArch is paused (its menu is open) does not reach the core: the C64's keyboard
// stays as it was, and so does the pad.
func TestSelectWhilePaused(t *testing.T) {
	h := newHarness(t)
	h.svc.Command(tctx(t), CmdOpen, nil)
	h.waitStart(t)
	h.svc.App.line("GET_STATUS PAUSED commodore_c64,Cave Runner,crc32=1234") // seen first: the game is on
	sx, sy := px(0.43, 0.07)
	h.touch(t, 0, "down", sx, sy)
	h.touch(t, 0, "up", sx, sy)
	h.svc.App.line("GET_STATUS PAUSED commodore_c64,Cave Runner,crc32=1234")
	if got := h.got(); !slices.Equal(got, []string{cmdStatus}) {
		t.Fatalf("got %v", got)
	}
	h.svc.App.mu.Lock()
	kbd := h.svc.App.kbd
	h.svc.App.mu.Unlock()
	if kbd {
		t.Fatal("the keyboard came up while paused")
	}
}

// A RetroArch restart after a crash reads the overlay config as last written (the empty one first
// while the controls are hidden): it is not switched again, where counting from the pad landed on the
// keyboard pad.
func TestControlsHiddenAcrossCrashRestart(t *testing.T) {
	isGamepad = func(path string) bool { return path == "/dev/input/event5" }
	t.Cleanup(func() { isGamepad = func(string) bool { return false } })
	h := newHarness(t)
	h.svc.App.Overlays = func(int) error { return nil }
	h.panel.inputs = []addonapi.PanelInput{{Path: "/dev/input/event5", Name: "Pad", Kind: "gamepad"}}
	h.svc.Command(tctx(t), CmdOpen, nil)
	h.waitStart(t)
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end) && len(h.got()) < 2; time.Sleep(time.Millisecond) {
	}
	if got := h.got(); !slices.Equal(got, []string{cmdOverlayNext, cmdOverlayNext}) {
		t.Fatalf("got %v", got)
	}
	r, w := io.Pipe()
	go func() {
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			h.mu.Lock()
			h.lines = append(h.lines, sc.Text())
			h.mu.Unlock()
		}
	}()
	h.svc.App.setStdin(w) // RetroArch started again after a crash
	h.svc.App.line("GET_STATUS CONTENTLESS")
	time.Sleep(3 * overlaySettle)
	for _, l := range h.got()[2:] {
		if l == cmdOverlayNext {
			t.Fatalf("switched after the restart: %v", h.got())
		}
	}
}
