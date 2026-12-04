package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/HuskerMinion/techo5-games/internal/addon"
	"github.com/HuskerMinion/techo5-games/internal/display"
	"github.com/HuskerMinion/techo5-games/internal/session"
	"github.com/HuskerMinion/techo5-games/internal/upload"
	"github.com/HuskerMinion/techo5/echod/pkg/addonapi"
)

// stopGrace is how long RetroArch gets to close before it is killed, when TECHO5 takes the screen
// back: TECHO5 waits 500 ms for the add-on to let go of it.
const stopGrace = 400 * time.Millisecond

// runner runs the RetroArch session for a lease, on the display the lease names. rotate is the -rotate
// flag: display.Auto takes the lease's rotation, anything else overrides it.
func runner(base session.Config, restarts, rotate int) addon.Runner {
	return func(ctx context.Context, lease addon.Lease, h addon.Hooks) error {
		c := base
		c.AudioSocket = lease.AudioSocket
		c.Display = leaseDisplay(lease, base.Display, rotate)
		plan, err := session.Build(c)
		if err != nil {
			return err
		}
		sup := &session.Supervisor{MaxRestarts: restarts, Grace: stopGrace, OnStdin: h.Stdin, OnLine: h.Line}
		if h.Reload != nil {
			h.Reload(func(label string) error { return reloadGame(c, plan.MainLog, sup, label) })
		}
		return sup.Run(ctx, plan)
	}
}

// reloadWait is how long reloadGame looks in RetroArch's log for the game GET_STATUS named.
var reloadWait = 3 * time.Second

// reloadGame starts RetroArch again with the game it just loaded, named label by GET_STATUS (its file
// name without the extension), as RetroArch's log names it.
func reloadGame(c session.Config, logPath string, sup *session.Supervisor, label string) error {
	var core, content string
	for end := time.Now().Add(reloadWait); ; time.Sleep(200 * time.Millisecond) {
		core, content = session.LastLoaded(logPath)
		base := filepath.Base(content)
		if core != "" && content != "" && strings.TrimSuffix(base, filepath.Ext(base)) == label {
			break
		}
		if time.Now().After(end) {
			return fmt.Errorf("RetroArch's log does not name %q", label)
		}
	}
	c.Core, c.Content = core, content
	plan, err := session.Build(c)
	if err != nil {
		return err
	}
	sup.Restart(plan.Main.Argv)
	return nil
}

// runAddon serves TECHO5's add-on API until ctx ends, reconnecting when the connection drops.
func runAddon(ctx context.Context, base session.Config, restarts, rotate int) {
	svc := &addon.Service{}
	app := &addon.App{
		Panel:    svc.Panel(),
		Run:      runner(base, restarts, rotate),
		OnChange: svc.Publish,
		// Touches arrive in the visible display, as the lease and -rotate make it.
		Size:     func(l addon.Lease) (int, int) { return leaseDisplay(l, base.Display, rotate).Visible() },
		Pointer:  func() (io.WriteCloser, error) { return startPointer(base) },
		Inputs:   func(paths []string) (io.WriteCloser, error) { return startInputs(base, paths) },
		Overlays: base.WriteOverlays,
	}
	svc.App = app
	svc.ControlsFile = filepath.Join(base.Data, "controls-hidden")
	svc.LoadControls()
	up := &upload.Server{Dir: filepath.Join(base.Data, "games"), Reserve: uploadReserve, OnChange: svc.UploadsChanged}
	if base.Display.Kind != display.DRM {
		// Without a GPU driver the N64 core draws its 3D in software: unplayable on the older Shows.
		up.Without = []string{"n64"}
	}
	up.ClearTemp()
	svc.Uploads = up
	up.Library = library{svc}
	svc.LibraryReady = up.RestoreLibrary
	svc.Address = func() string {
		if ip := lanIP(); ip != "" {
			return fmt.Sprintf("http://%s:%d", ip, upload.Port)
		}
		return ""
	}
	go serveUploads(ctx, up)
	for ctx.Err() == nil {
		c, err := addonapi.Dial(ctx, "")
		if err != nil {
			slog.Warn("games: TECHO5's add-on API is not answering", "err", err)
		} else {
			slog.Info("games: connected to TECHO5")
			svc.Serve(ctx, c)
			if ctx.Err() == nil {
				slog.Info("games: TECHO5's add-on API went away", "err", c.Err())
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(3 * time.Second):
		}
	}
	app.Close()
	up.Close()
}

// startPointer starts vpointer in the running session; it ends when its input is closed or the
// display goes.
func startPointer(c session.Config) (io.WriteCloser, error) {
	argv, env, ok := c.PointerCommand()
	if !ok {
		return nil, errors.New("this display has no virtual pointer")
	}
	return startHelper(argv, env)
}

// startInputs starts vinput on the lent devices in the running session; it ends when its input is
// closed or the display goes.
func startInputs(c session.Config, paths []string) (io.WriteCloser, error) {
	argv, env, ok := c.InputsCommand(paths)
	if !ok {
		return nil, errors.New("this display takes no keyboards")
	}
	return startHelper(argv, env)
}

// startHelper starts a session helper that reads its standard input until it is closed.
func startHelper(argv, env []string) (io.WriteCloser, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	w, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go cmd.Wait()
	return w, nil
}

// uploadReserve is the space uploads leave free on the device's data partition, for TECHO5, saves and
// the other add-ons.
const uploadReserve = 300 << 20

// serveUploads serves the upload page until ctx ends. It answers only while someone has opened it on
// the device; the rest of the time every page says it is closed.
func serveUploads(ctx context.Context, up *upload.Server) {
	srv := &http.Server{
		Addr:              fmt.Sprintf(":%d", upload.Port),
		Handler:           up.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("games: the upload page could not start", "err", err)
	}
}

// lanIP is the device's address on its network: the one its default route leaves from. Dialing UDP
// sends nothing.
func lanIP() string {
	c, err := net.Dial("udp4", "192.0.2.1:9")
	if err != nil {
		return ""
	}
	defer c.Close()
	if a, ok := c.LocalAddr().(*net.UDPAddr); ok {
		return a.IP.String()
	}
	return ""
}

// What a lease's device and connector may be: they go into xorg.conf and wlr-randr's command line.
var (
	leaseDevice    = regexp.MustCompile(`^/dev/(fb[0-9]{1,2}|dri/card[0-9]{1,2})$`)
	leaseConnector = regexp.MustCompile(`^[A-Za-z0-9-]{1,32}$`)
)

// leaseDisplay is the display TECHO5 lent: the lease's kind, device, connector, size and rotation
// (rotate, the -rotate flag, overrides the rotation unless it is display.Auto). The add-on's own
// detection, detected, is used instead when the lease leaves the display out or names one of a
// different kind: the session's other settings were chosen for that kind at start.
func leaseDisplay(l addon.Lease, detected display.Info, rotate int) display.Info {
	kind := display.Kind(l.Kind)
	ok := (kind == display.DRM || kind == display.FBDev) && leaseDevice.MatchString(l.Device) &&
		l.Width > 0 && l.Width <= 8192 && l.Height > 0 && l.Height <= 8192 &&
		display.ValidRotation(l.Rotation) && l.Rotation != display.Auto &&
		(kind == display.FBDev || leaseConnector.MatchString(l.Connector))
	if !ok || kind != detected.Kind {
		if l.Kind != "" {
			slog.Warn("games: the lease's display is not usable; using the one found at start",
				"kind", l.Kind, "device", l.Device, "width", l.Width, "height", l.Height, "rotation", l.Rotation)
		}
		return detected
	}
	info := display.Info{Kind: kind, Device: l.Device, Width: l.Width, Height: l.Height, Rotation: l.Rotation}
	if kind == display.DRM {
		info.Connector = l.Connector
	}
	if rotate != display.Auto {
		info.Rotation = rotate
	}
	if info != detected {
		slog.Info("games: display from the lease", "kind", info.Kind, "device", info.Device,
			"width", info.Width, "height", info.Height, "rotation", info.Rotation)
	}
	return info
}
