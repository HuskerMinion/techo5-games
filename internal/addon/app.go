// Package addon is the games player as a TECHO5 add-on: commands from Home Assistant and voice (open,
// back, close), its tile page, the screen it takes from TECHO5 and gives back, and the touch pad that
// drives RetroArch.
package addon

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/HuskerMinion/techo5-games/internal/display"
	"github.com/HuskerMinion/techo5-games/internal/pad"
)

// Panel is TECHO5's screen: taken for the games and given back.
type Panel interface {
	Take(ctx context.Context) (Lease, error)
	Release(ctx context.Context) error
}

// Runner runs RetroArch on the leased screen until ctx ends or it gives up.
type Runner func(ctx context.Context, lease Lease, h Hooks) error

// Hooks connect a run to the App: Stdin gets the write end of RetroArch's standard input (one per
// start), where its commands go as lines, and Line each line RetroArch writes to its standard output.
type Hooks struct {
	Stdin func(io.WriteCloser)
	Line  func(string)
	// Reload is given the run's way to start RetroArch again with the game it just loaded, the one
	// GET_STATUS calls label (reload.go).
	Reload func(reload func(label string) error)
}

// RetroArch's stdin commands the add-on sends.
const (
	cmdMenuToggle = "MENU_TOGGLE"
	cmdQuit       = "QUIT"
)

// Remote sends RetroPad messages to RetroArch's network remote.
type Remote interface {
	Send(msg []byte) error
}

// udpRemote is the Remote over UDP on the local host.
type udpRemote struct {
	mu   sync.Mutex
	conn net.Conn
}

func (u *udpRemote) Send(msg []byte) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.conn == nil {
		c, err := net.Dial("udp", net.JoinHostPort("127.0.0.1", strconv.Itoa(pad.Port)))
		if err != nil {
			return err
		}
		u.conn = c
	}
	_, err := u.conn.Write(msg)
	return err
}

// App shows RetroArch, starting it on Open and stopping it on Close.
type App struct {
	Panel Panel
	Run   Runner
	// OnChange is told when RetroArch starts or stops showing.
	OnChange func(showing bool)
	// Remote takes the pad's buttons; UDP to RetroArch's network remote if nil.
	Remote Remote
	// Size is the visible display's size in pixels for a lease (touches arrive in it); the lease's
	// size turned by its rotation if nil.
	Size func(Lease) (w, h int)
	// Pointer starts vpointer in the running session and returns its standard input; the keyboard
	// has no pointer if nil.
	Pointer func() (io.WriteCloser, error)
	// Inputs starts vinput on lent devices' paths in the running session and returns its standard
	// input (closing it ends vinput); lent keyboards and mice are not used if nil.
	Inputs func(paths []string) (io.WriteCloser, error)
	// Overlays rewrites RetroArch's overlay config with overlay first (controls.go) coming first, for
	// its next load of them; nothing is rewritten if nil.
	Overlays func(first int) error

	mu      sync.Mutex
	running bool
	stop    context.CancelFunc
	ended   chan struct{}
	stdin   io.WriteCloser
	w, h    int                  // the visible display of this run
	fingers map[int][]pad.Button // what each finger holds, by finger id
	held    map[pad.Button]int   // how many fingers hold each button
	udp     udpRemote
	sendMu  sync.Mutex // keeps messages to RetroArch in order

	kbd         bool           // the C64's keyboard is up (keyboard.go)
	askedStatus bool           // Select went down: the next GET_STATUS answer says what it did
	ptrFinger   int            // the finger on the keyboard, or -1
	ptr         io.WriteCloser // vpointer's input, while it runs

	inputs []string       // the lent input devices' paths (inputs.go)
	vin    io.WriteCloser // vinput's input, while it runs

	controlsOff    bool       // the player turned the on-screen controls off (controls.go)
	padLent        bool       // a game pad is lent: the controls hide
	overlay        int        // the overlay RetroArch shows
	overlayKnown   bool       // and it has settled since RetroArch started
	overlayFirst   int        // the overlay the config puts first: RetroArch shows it after a load
	overlayWriteMu sync.Mutex // one overlay config write at a time (syncControls)
	content        string     // the game RetroArch said is running ("" for none)
	statusSeen     bool       // and it has said since it started
	reloads        int        // games loaded or closed: overlay reloads

	reload func(label string) error // this run's (Hooks.Reload)
	loaded map[string]int           // games loaded by system since RetroArch started (reload.go)
}

// ErrNotShowing is returned for what needs RetroArch on the screen.
var ErrNotShowing = errors.New("the games are not open")

// Showing says whether RetroArch holds the screen.
func (a *App) Showing() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.running
}

// Open takes the screen and starts RetroArch, if it is not on the screen already. Call it at once on a
// command or a tap: TECHO5 gives the screen only right after one.
func (a *App) Open(ctx context.Context) error {
	a.mu.Lock()
	if a.running {
		a.mu.Unlock()
		return nil
	}
	lease, err := a.Panel.Take(ctx)
	if err != nil {
		a.mu.Unlock()
		return err
	}
	runCtx, stop := context.WithCancel(context.Background())
	a.running, a.stop, a.ended, a.stdin = true, stop, make(chan struct{}), nil
	a.w, a.h = a.size(lease)
	a.fingers, a.held = map[int][]pad.Button{}, map[pad.Button]int{}
	a.ptrFinger = -1
	a.inputs = inputPaths(lease.Inputs)
	a.padLent = padLent(lease.Inputs)
	ended := a.ended
	a.mu.Unlock()
	a.changed(true)
	go a.run(runCtx, lease, ended)
	return nil
}

func (a *App) size(l Lease) (int, int) {
	if a.Size != nil {
		return a.Size(l)
	}
	return display.Info{Width: l.Width, Height: l.Height, Rotation: l.Rotation}.Visible()
}

func (a *App) run(ctx context.Context, lease Lease, ended chan struct{}) {
	// Each run writes the overlay config with the pad first (session.Build); a restart after a crash
	// within it does not, so the config keeps what syncControls last wrote (setStdin).
	a.mu.Lock()
	a.overlayFirst = overlayPad
	a.mu.Unlock()
	err := a.Run(ctx, lease, Hooks{Stdin: a.setStdin, Line: a.line, Reload: a.setReload})
	if err != nil && ctx.Err() == nil {
		slog.Error("games: ended", "err", err)
	}
	// The panel is given back before running is cleared, under the lock, so an Open meanwhile waits
	// and takes it afresh: TECHO5's release is the add-on's, and would end a lease taken before it.
	a.mu.Lock()
	a.stdin = nil
	a.reload = nil
	a.fingers, a.held = nil, nil
	a.closePointerLocked()
	a.closeInputsLocked()
	a.inputs = nil
	rctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	if err := a.Panel.Release(rctx); err != nil {
		slog.Debug("games: panel.release", "err", err)
	}
	cancel()
	a.running, a.stop = false, nil
	a.changed(false) // before an Open can start the next one, so the two never cross
	a.mu.Unlock()
	close(ended)
}

// setStdin takes a new RetroArch start's stdin. Fingers held on the old one are let go.
func (a *App) setStdin(w io.WriteCloser) {
	a.mu.Lock()
	a.stdin = w
	a.fingers, a.held = map[int][]pad.Button{}, map[pad.Button]int{}
	a.closePointerLocked() // a new RetroArch starts on the full pad
	a.startInputsLocked()  // cage is up: RetroArch runs in it
	// RetroArch shows the config's first overlay: the pad on a run's first start (run), what was last
	// written after a crash restart.
	a.overlay, a.overlayKnown = a.overlayFirst, false
	a.content, a.statusSeen = "", false
	a.loaded = map[string]int{}
	a.reloads++ // a settle from before this start never marks it settled
	a.mu.Unlock()
	go a.watch(w)
}

func (a *App) changed(showing bool) {
	if a.OnChange != nil {
		a.OnChange(showing)
	}
}

// Close stops RetroArch and gives the screen back, waiting until both are done.
func (a *App) Close() {
	a.mu.Lock()
	stop, ended := a.stop, a.ended
	a.mu.Unlock()
	if stop == nil {
		return
	}
	stop()
	<-ended
}

// Command sends one command line to RetroArch ("MENU_TOGGLE", "QUIT").
func (a *App) Command(line string) error {
	a.mu.Lock()
	w := a.stdin
	a.mu.Unlock()
	if w == nil {
		return ErrNotShowing
	}
	a.sendMu.Lock()
	defer a.sendMu.Unlock()
	_, err := io.WriteString(w, line+"\n")
	return err
}

// Back opens or closes RetroArch's menu.
func (a *App) Back() error { return a.Command(cmdMenuToggle) }

func (a *App) remote() Remote {
	if a.Remote != nil {
		return a.Remote
	}
	return &a.udp
}

// press is one change to send: a RetroPad button down or up, or the Menu button.
type press struct {
	b    pad.Button
	down bool
}

// Touch turns a touch from TECHO5 into pad presses. Each finger (PanelTouch.ID) holds the buttons
// under it; a button is down while any finger holds it, and only changes are sent. A move or an up with
// no finger down is dropped.
func (a *App) Touch(t PanelTouch) error { return a.touch(fingerID(t), t) }

// fingerID is the finger a touch belongs to: TECHO5's compact finger id (0 to 9). A TECHO5 older than
// multi-touch sends no id, and every touch is finger 0.
func fingerID(t PanelTouch) int { return t.ID }

func (a *App) touch(id int, t PanelTouch) error {
	a.mu.Lock()
	if !a.running || a.fingers == nil {
		a.mu.Unlock()
		return ErrNotShowing
	}
	if a.hiddenLocked() {
		a.mu.Unlock()
		return nil // the on-screen controls are hidden: touches press nothing
	}
	if a.kbd && a.pointerTouch(id, t) {
		a.mu.Unlock()
		return nil
	}
	layout := pad.Layout
	if a.kbd {
		layout = pad.KeyboardLayout
	}
	prev, down := a.fingers[id]
	var now []pad.Button
	switch t.Phase {
	case "down", "move":
		if t.Phase == "move" && !down {
			a.mu.Unlock()
			return nil
		}
		now = pad.HitIn(layout, t.X, t.Y, a.w, a.h)
		a.fingers[id] = now
	default: // up, cancel
		if !down {
			a.mu.Unlock()
			return nil
		}
		delete(a.fingers, id)
	}
	var changes []press
	for _, b := range prev {
		if !slices.Contains(now, b) {
			if a.held[b]--; a.held[b] <= 0 {
				delete(a.held, b)
				changes = append(changes, press{b, false})
			}
		}
	}
	for _, b := range now {
		if !slices.Contains(prev, b) {
			if a.held[b]++; a.held[b] == 1 {
				changes = append(changes, press{b, true})
			}
		}
	}
	a.mu.Unlock()
	return a.send(changes)
}

// send passes changes on, in order: the Menu button toggles RetroArch's menu when it goes down.
func (a *App) send(changes []press) error {
	var first error
	for _, c := range changes {
		var err error
		switch {
		case c.b == pad.Menu && c.down:
			err = a.Command(cmdMenuToggle)
		case c.b == pad.Menu:
		default:
			a.sendMu.Lock()
			err = a.remote().Send(pad.Message(c.b, c.down))
			a.sendMu.Unlock()
			if c.b == pad.Select && c.down && err == nil {
				// Select may have shown or hidden the C64's keyboard: RetroArch's answer says
				// what is running (line).
				a.mu.Lock()
				a.askedStatus = true
				a.mu.Unlock()
				err = a.Command(cmdStatus)
			}
		}
		if err != nil && first == nil {
			first = err
		}
	}
	return first
}
