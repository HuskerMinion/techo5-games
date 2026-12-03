package addon

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/HuskerMinion/techo5/echod/pkg/addonapi"
)

// Commands, as addon.json declares them.
const (
	CmdOpen  = "open"
	CmdBack  = "back" // opens or closes RetroArch's menu
	CmdClose = "close"
)

// EntityShowing is the binary_sensor, as addon.json declares it: RetroArch holds the screen.
const EntityShowing = "showing"

// The tile page's buttons.
const (
	buttonOpen        = "open_games"
	buttonUpload      = "upload_open"
	buttonUploadClose = "upload_close"
	buttonControls    = "controls_toggle"
)

// uploadFor is how long a tap on Add games opens the upload page.
const uploadFor = 15 * time.Minute

// Uploads is the upload page as the tile page drives it.
type Uploads interface {
	Open(d time.Duration) string
	Close()
	State() (code string, until time.Time, ok bool)
}

// Service is the add-on on TECHO5's API: it answers commands, draws the tile page and keeps the
// entities, with App doing the work.
type Service struct {
	App *App
	// Uploads is the LAN upload page, opened from the tile page; none if nil.
	Uploads Uploads
	// Address is where a phone or computer finds the upload page ("http://198.51.100.20:32520"); it
	// is looked up when the page opens.
	Address func() string
	// ControlsFile is where the player's choice to hide the on-screen controls is kept (the file is
	// there while they are off); not kept if "".
	ControlsFile string
	// LibraryReady is told (on its own goroutine) when TECHO5 connects and whenever the library
	// becomes reachable: games put on the device from it are kept again if the cache dropped them.
	LibraryReady func(ctx context.Context)

	mu  sync.Mutex
	api *addonapi.Client
}

// apiPanel is the Panel over the API.
type apiPanel struct{ s *Service }

func (p apiPanel) client() (*addonapi.Client, error) {
	p.s.mu.Lock()
	defer p.s.mu.Unlock()
	if p.s.api == nil {
		return nil, errors.New("TECHO5 is not connected")
	}
	return p.s.api, nil
}

func (p apiPanel) Take(ctx context.Context) (Lease, error) {
	c, err := p.client()
	if err != nil {
		return Lease{}, err
	}
	l, err := c.PanelTake(ctx)
	if err == nil && len(l.Inputs) > 0 {
		logInputs("games: controllers lent", l.Inputs)
	}
	return l, err
}

func (p apiPanel) Release(ctx context.Context) error {
	c, err := p.client()
	if err != nil {
		return err
	}
	return c.PanelRelease(ctx)
}

// Panel is the screen as TECHO5 lends it, for App.
func (s *Service) Panel() Panel { return apiPanel{s} }

// Serve runs on one connection to TECHO5 until it ends: the tile page and the entities are set,
// then commands, taps and the panel's events are answered. RetroArch is closed when the connection
// goes (TECHO5 has taken the screen back by then).
func (s *Service) Serve(ctx context.Context, c *addonapi.Client) {
	s.mu.Lock()
	s.api = c
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.api = nil
		s.mu.Unlock()
		s.App.Close()
	}()
	go func() {
		select {
		case <-ctx.Done():
			c.Close()
		case <-c.Done():
		}
	}()
	s.drawTile(ctx)
	s.Publish(s.App.Showing())
	if s.LibraryReady != nil {
		go s.LibraryReady(ctx)
	}
	// Touches go to the pad one at a time, off this loop: each can wait on RetroArch, and the panel's
	// state (the screen taken back) must never queue behind them.
	touches := make(chan PanelTouch, 64)
	defer close(touches)
	go func() {
		for t := range touches {
			if err := s.App.Touch(t); err != nil && !errors.Is(err, ErrNotShowing) {
				slog.Debug("games: a touch was not passed on", "err", err)
			}
		}
	}()
	for ev := range c.Events() {
		switch ev.Event {
		case addonapi.EventCommand:
			var ce addonapi.CommandEvent
			if ev.Decode(&ce) == nil {
				go s.answer(c, ce)
			}
		case addonapi.EventTouch:
			var te addonapi.TouchEvent
			if ev.Decode(&te) == nil {
				go s.tapped(ctx, te.ID)
			}
		case addonapi.EventSettings:
			// No settings yet.
		case addonapi.EventLibraryState:
			if st, ok := addonapi.LibraryStateOf(ev); ok && st.State == addonapi.LibraryOK && s.LibraryReady != nil {
				go s.LibraryReady(ctx)
			}
		case addonapi.EventPanelState:
			var st PanelState
			if ev.Decode(&st) == nil && !st.Active {
				// TECHO5 took the screen back (a swipe, the buttons, the wake word, an alarm): the
				// game stops at once, then the panel is given back.
				slog.Info("games: the screen was taken back", "reason", st.Reason)
				go s.App.Close()
			}
		case addonapi.EventPanelTouch:
			var t PanelTouch
			if ev.Decode(&t) == nil {
				select {
				case touches <- t:
				default:
					// The page is behind: a move is dropped; a finger down or up takes the oldest
					// queued touch's place, so this loop never waits.
					if t.Phase != addonapi.PanelTouchMove {
						select {
						case <-touches:
						default:
						}
						select {
						case touches <- t:
						default:
						}
					}
				}
			}
		case addonapi.EventPanelInput:
			// Controllers and keyboards TECHO5 lends come and go: RetroArch (SDL) finds game pads in
			// /dev/input itself; keyboards and mice go through vinput.
			var in addonapi.PanelInputs
			if ev.Decode(&in) == nil {
				logInputs("games: controllers changed", in.Inputs)
				s.App.SetInputs(in.Inputs)
			}
		case addonapi.EventPanelKey:
			var k PanelKey
			if ev.Decode(&k) == nil && k.Key == addonapi.PanelKeyBack {
				go s.App.Back()
			}
		}
	}
}

// Publish sets the entities.
func (s *Service) Publish(showing bool) {
	s.mu.Lock()
	c := s.api
	s.mu.Unlock()
	if c == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := c.SetEntity(ctx, EntityShowing, showing); err != nil {
		slog.Debug("games: entity", "id", EntityShowing, "err", err)
	}
}

// drawTile sets the add-on's page under the Add-ons tab: Play, and Add games for the upload page,
// with its address and code while it is open.
func (s *Service) drawTile(ctx context.Context) {
	s.mu.Lock()
	c := s.api
	s.mu.Unlock()
	if c == nil {
		return
	}
	if err := s.setScene(ctx, c, s.tileBlocks()); err != nil {
		slog.Warn("games: the tile page was not taken", "err", err)
	}
}

func (s *Service) setScene(ctx context.Context, c *addonapi.Client, b addonapi.Block) error {
	sctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return c.SetScene(sctx, addonapi.OnPage, b)
}

// tileBlocks is the tile page.
func (s *Service) tileBlocks() addonapi.Block {
	blocks := []addonapi.Block{
		addonapi.Text("Play on this screen. Swipe down from the top edge to come back."),
		addonapi.Button(buttonOpen, "Play", "mdi:gamepad-variant"),
		addonapi.Divider(),
	}
	if s.App != nil && s.App.ControlsHidden() {
		blocks = append(blocks,
			addonapi.Text("On-screen controls are off. Play with a Bluetooth controller."),
			addonapi.Button(buttonControls, "Show on-screen controls", "mdi:eye"))
	} else {
		blocks = append(blocks,
			addonapi.Text("On-screen controls hide by themselves while a Bluetooth controller is connected."),
			addonapi.Button(buttonControls, "Hide on-screen controls", "mdi:eye-off"))
	}
	if s.Uploads == nil {
		return addonapi.Column(blocks...)
	}
	blocks = append(blocks, addonapi.Divider())
	if code, until, ok := s.Uploads.State(); ok {
		addr := "this device's address, port 32520"
		if s.Address != nil {
			if a := s.Address(); a != "" {
				addr = a
			}
		}
		// The page is drawn once when it opens, so it says when it closes, not how long is left.
		blocks = append(blocks,
			addonapi.Text("On a phone or computer on your network, open "+addr+" and enter this code:"),
			addonapi.Title(code),
			addonapi.Text("It closes by itself at "+until.Format("3:04 PM")+"."),
			addonapi.Button(buttonUploadClose, "Stop adding games", "mdi:close"),
		)
	} else {
		blocks = append(blocks,
			addonapi.Text("Add or remove games from a phone or computer on your network."),
			addonapi.Button(buttonUpload, "Add games", "mdi:upload"),
		)
	}
	return addonapi.Column(blocks...)
}

// UploadsChanged redraws the tile page when the upload page opens or closes.
func (s *Service) UploadsChanged() { s.drawTile(context.Background()) }

// tapped handles the tile page's buttons.
func (s *Service) tapped(ctx context.Context, id string) {
	switch id {
	case buttonUpload:
		if s.Uploads != nil {
			s.Uploads.Open(uploadFor) // redraws through UploadsChanged
		}
		return
	case buttonUploadClose:
		if s.Uploads != nil {
			s.Uploads.Close()
		}
		return
	case buttonControls:
		s.setControlsHidden(!s.App.ControlsHidden())
		s.drawTile(ctx)
		return
	case buttonOpen:
	default:
		return
	}
	sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := s.open(sctx); err != nil {
		slog.Warn("games: could not open", "err", err)
	}
}

// answer carries out a command and answers it with words for Home Assistant to say.
func (s *Service) answer(c *addonapi.Client, ce addonapi.CommandEvent) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ok, text := s.Command(ctx, ce.Command, ce.Args)
	if ce.Call == 0 {
		return // a button in Home Assistant: nothing waits for words
	}
	rctx, rcancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer rcancel()
	if err := c.ReplyCommand(rctx, ce.Call, ok, text); err != nil {
		slog.Debug("games: a command's answer was not taken", "err", err)
	}
}

// Command carries out one command: whether it worked, and what to say.
func (s *Service) Command(ctx context.Context, name string, args map[string]any) (bool, string) {
	switch name {
	case CmdOpen:
		if err := s.open(ctx); err != nil {
			return false, couldNot(err)
		}
		return true, "Opening the games."
	case CmdBack:
		if err := s.App.Back(); err != nil {
			return false, couldNot(err)
		}
		return true, ""
	case CmdClose:
		if !s.App.Showing() {
			return true, "The games aren't open."
		}
		s.App.Close()
		return true, "Closed."
	}
	return false, "I don't know that one."
}

// Voice turns: a command said to the device reaches the add-on while the device's own voice turn
// (thinking, then speaking the answer) still has the screen, and TECHO5 refuses the panel until it
// ends. The command is answered at once, so the answer can be spoken, and the screen is taken when
// the turn is over, trying every VoiceRetry for up to VoiceWait.
var (
	VoiceRetry = 300 * time.Millisecond
	VoiceWait  = 8 * time.Second
)

// open opens the games for a command or a tap: at once, or after the device's voice turn (see
// VoiceRetry).
func (s *Service) open(ctx context.Context) error {
	err := s.App.Open(ctx)
	if !voiceBusy(err) {
		return err
	}
	go func() {
		deadline := time.Now().Add(VoiceWait)
		for time.Now().Before(deadline) {
			time.Sleep(VoiceRetry)
			sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			err = s.App.Open(sctx)
			cancel()
			if !voiceBusy(err) {
				if err != nil {
					slog.Warn("games: could not open after the voice turn", "err", err)
				}
				return
			}
		}
		slog.Warn("games: the voice turn kept the screen", "err", err)
	}()
	return nil
}

// voiceBusy says whether TECHO5 refused the panel because its voice turn has the screen.
func voiceBusy(err error) bool {
	var ae *addonapi.Error
	return errors.As(err, &ae) && ae.Code == addonapi.CodeBusy && strings.Contains(ae.Message, "("+addonapi.PanelReasonVoice+")")
}

func couldNot(err error) string {
	if errors.Is(err, ErrNotShowing) {
		return "The games aren't open."
	}
	var ae *addonapi.Error
	if errors.As(err, &ae) && (ae.Code == addonapi.CodeDenied || ae.Code == addonapi.CodeBusy || ae.Code == addonapi.CodeRateLimited) {
		return "The screen isn't free right now."
	}
	slog.Warn("games: command failed", "err", err)
	return "The games couldn't do that."
}

// logInputs logs the input devices TECHO5 lends: their names and kinds, not their paths.
func logInputs(msg string, in []addonapi.PanelInput) {
	names := make([]string, 0, len(in))
	for _, i := range in {
		names = append(names, i.Name+" ("+i.Kind+")")
	}
	slog.Info(msg, "count", len(in), "devices", names)
}

// LoadControls takes the player's on-screen controls choice from ControlsFile.
func (s *Service) LoadControls() {
	if s.ControlsFile == "" {
		return
	}
	_, err := os.Stat(s.ControlsFile)
	s.App.SetControlsHidden(err == nil)
}

// setControlsHidden turns the on-screen controls off or on and keeps the choice.
func (s *Service) setControlsHidden(off bool) {
	s.App.SetControlsHidden(off)
	if s.ControlsFile == "" {
		return
	}
	var err error
	if off {
		err = os.WriteFile(s.ControlsFile, nil, 0o600)
	} else if err = os.Remove(s.ControlsFile); errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	if err != nil {
		slog.Warn("games: the on-screen controls choice was not kept", "err", err)
	}
}

// API is TECHO5's add-on API while it is connected, nil while it is not.
func (s *Service) API() *addonapi.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.api
}
