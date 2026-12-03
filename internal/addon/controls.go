package addon

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/HuskerMinion/techo5-games/internal/pad"
	"github.com/HuskerMinion/techo5/echod/pkg/addonapi"
)

// The on-screen controls hide while a game pad is lent (TECHO5 hands paired controllers over with the
// screen) and when the player turns them off on the tile page. Hidden, touches press nothing; the
// top-edge swipe is TECHO5's and still ends the games.
//
// RetroArch shows one of three overlays (pad.OverlayCfg): 0 the pad, 1 the pad while the C64's keyboard
// is up, 2 nothing. Its only way to change overlay is OVERLAY_NEXT, one step round the three, so the
// add-on keeps count of the one showing.
const (
	overlayPad      = 0
	overlayKeyboard = 1
	overlayNone     = 2
	overlayCount    = 3
)

// statusEvery is how often RetroArch is asked what is running, to see a game load or close.
// statusFirst is how often it is asked as it starts, until it answers (0: not waited for).
var (
	statusEvery = 2 * time.Second
	statusFirst = 250 * time.Millisecond
	startWait   = 30 * time.Second
)

// watch sets the overlay once RetroArch has settled after starting with stdin w, then asks it what is
// running every statusEvery until it stops or starts again. RetroArch is settled overlaySettle after
// its first answer: an answer says its loop reads commands, and cage, RetroArch and its overlays take
// longer to start on a slow board than any fixed wait would allow.
func (a *App) watch(w io.WriteCloser) {
	if statusFirst > 0 {
		for end := time.Now().Add(startWait); time.Now().Before(end); time.Sleep(statusFirst) {
			a.mu.Lock()
			same, seen := a.stdin == w, a.statusSeen
			a.mu.Unlock()
			if !same {
				return
			}
			if seen {
				break
			}
			if a.Command(cmdStatus) != nil {
				return
			}
		}
	}
	a.mu.Lock()
	n := a.reloads
	a.mu.Unlock()
	time.Sleep(overlaySettle)
	a.mu.Lock()
	same := a.stdin == w
	// A game that loaded meanwhile reloads the overlays: its own settle sets them (contentChangedLocked).
	settle := same && a.reloads == n
	if settle {
		a.overlayKnown = true
	}
	a.mu.Unlock()
	if !same {
		return
	}
	if settle {
		a.syncControls()
	}
	for {
		time.Sleep(statusEvery)
		a.mu.Lock()
		same := a.stdin == w
		a.mu.Unlock()
		if !same || a.Command(cmdStatus) != nil {
			return
		}
	}
}

// contentChangedLocked follows a game loaded or closed: RetroArch has reloaded its overlays and shows
// the config's first (overlayFirst, kept as the one that should show), the C64's keyboard is gone, and
// once RetroArch settles the right overlay is set again if that changed meanwhile. A slow board loads
// the overlays well after the game, so a switch alone would be lost (and the controls stay up).
// a.mu is held.
func (a *App) contentChangedLocked() {
	if a.kbd {
		a.setKeyboardLocked(false)
	}
	a.overlay, a.overlayKnown = a.overlayFirst, false
	a.reloads++
	n := a.reloads
	go func() {
		time.Sleep(overlaySettle)
		a.mu.Lock()
		same := a.reloads == n && a.stdin != nil
		if same {
			a.overlayKnown = true
		}
		a.mu.Unlock()
		if same {
			a.syncControls()
		}
	}()
}

// overlaySettle is how long after RetroArch first answers (or a game loads) the overlay is set:
// RetroArch loads its overlays then, and a switch before that is lost.
var overlaySettle = time.Second

// isGamepad says whether a lent input device is a game pad: it has a pad's or a joystick's buttons
// (BTN_SOUTH or BTN_JOYSTICK). A keyboard's mouse part is not one, whatever TECHO5 calls it.
var isGamepad = func(path string) bool {
	b, err := os.ReadFile(filepath.Join("/sys/class/input", filepath.Base(path), "device", "capabilities", "key"))
	if err != nil {
		return false
	}
	return keyBit(string(b), 0x130) || keyBit(string(b), 0x120)
}

// keyBit reads one bit of a sysfs capability mask: hex words, the highest first, each as wide as the
// kernel's long (16 hex digits on a 64-bit kernel, 8 on a 32-bit one).
func keyBit(mask string, bit int) bool {
	words := strings.Fields(mask)
	width := 32
	for _, w := range words {
		if len(w) > 8 {
			width = 64
		}
	}
	i := len(words) - 1 - bit/width
	if i < 0 {
		return false
	}
	var v uint64
	for _, c := range words[i] {
		v <<= 4
		switch {
		case c >= '0' && c <= '9':
			v |= uint64(c - '0')
		case c >= 'a' && c <= 'f':
			v |= uint64(c-'a') + 10
		default:
			return false
		}
	}
	return v>>(bit%width)&1 == 1
}

func padLent(in []addonapi.PanelInput) bool {
	for _, i := range in {
		if i.Path != "" && isGamepad(i.Path) {
			return true
		}
	}
	return false
}

// ControlsHidden says whether the player turned the on-screen controls off.
func (a *App) ControlsHidden() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.controlsOff
}

// SetControlsHidden turns the on-screen controls off or on, as the tile page's switch says.
func (a *App) SetControlsHidden(off bool) {
	a.mu.Lock()
	a.controlsOff = off
	a.mu.Unlock()
	a.syncControls()
}

// hiddenLocked says whether the on-screen controls are hidden now. a.mu is held.
func (a *App) hiddenLocked() bool { return a.controlsOff || a.padLent }

// syncControls lets go of buttons held by fingers when the controls hide, and moves RetroArch to the
// overlay that should show.
func (a *App) syncControls() {
	a.mu.Lock()
	var changes []press
	if a.hiddenLocked() {
		changes = a.releaseAllLocked()
	}
	steps := 0
	// The overlay RetroArch's next load should show: a load drops the C64's keyboard.
	first := overlayPad
	if a.hiddenLocked() {
		first = overlayNone
	}
	rewrite := a.stdin != nil && a.Overlays != nil && first != a.overlayFirst
	if rewrite {
		a.overlayFirst = first
	}
	if a.stdin != nil && a.overlayKnown {
		want := overlayPad
		switch {
		case a.hiddenLocked():
			want = overlayNone
		case a.kbd:
			want = overlayKeyboard
		}
		steps = (want - a.overlay + overlayCount) % overlayCount
		a.overlay = want
	}
	a.mu.Unlock()
	if rewrite {
		// One write at a time, each of the latest choice, so two quick changes never land out of
		// order (or on the same temporary file).
		a.overlayWriteMu.Lock()
		a.mu.Lock()
		latest := a.overlayFirst
		a.mu.Unlock()
		if err := a.Overlays(latest); err != nil {
			slog.Warn("games: overlay config not written", "err", err)
		}
		a.overlayWriteMu.Unlock()
	}
	if len(changes) > 0 {
		a.send(changes)
	}
	for range steps {
		if err := a.Command(cmdOverlayNext); err != nil {
			slog.Debug("games: overlay not switched", "err", err)
			return
		}
	}
}

// releaseAllLocked lets go of every finger: the buttons they held go up. a.mu is held.
func (a *App) releaseAllLocked() []press {
	var changes []press
	for b := range a.held {
		changes = append(changes, press{b, false})
	}
	if a.fingers != nil {
		a.fingers, a.held = map[int][]pad.Button{}, map[pad.Button]int{}
	}
	return changes
}
