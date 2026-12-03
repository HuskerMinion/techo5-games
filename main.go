// techo5-games runs RetroArch full screen on a TECHO5 device, with an on-screen gamepad over the touch
// screen. It installs its own aarch64 runtime into its data folder on first start (see
// internal/runtime), picks the display path (internal/display) and runs the session (internal/session).
//
// It is an add-on, run by the TECHO5 daemon as its own unprivileged user (internal/addon): it opens
// on a command from Home Assistant or a tap on its tile page, on the screen TECHO5 lends it. Run by
// hand, without TECHO5's API, it starts the session at once (RetroArch's menu, or -core with
// -content), with TECHO5 paused by hand (for testing).
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/HuskerMinion/techo5-games/internal/display"
	"github.com/HuskerMinion/techo5-games/internal/runtime"
	"github.com/HuskerMinion/techo5-games/internal/session"
	"github.com/HuskerMinion/techo5/echod/pkg/addonapi"
)

// version is stamped by build.sh.
var version = "0.1.0-dev"

func main() {
	var (
		dataDir     = flag.String("data", "/data/techo5-linux/games", "where the runtime, saves and states are kept")
		core        = flag.String("core", "", "a libretro core (.so) to load; with -content the game starts at once, else RetroArch starts in its menu")
		content     = flag.String("content", "", "a game file to start with -core")
		rotate      = flag.Int("rotate", display.Auto, "rotation in degrees: 0, 90, 180, 270 (default: a Show's portrait panel turns to landscape, 270 on DRM and 90 on a framebuffer; else 0)")
		installOnly = flag.Bool("install-only", false, "install or update the runtime, then exit")
		reinstall   = flag.Bool("reinstall", false, "wipe and install the runtime again")
		restarts    = flag.Int("max-restarts", 3, "how often RetroArch is restarted after a crash")
		alsaDev     = flag.String("alsa-device", "hw:0,0", "the playback device for the game's sound (hw:0,23 on an Echo Spot)")
		shmShim     = flag.String("shm-shim", "auto", "System V shared memory for RetroArch and Xorg from a preloaded shim: on, off, or auto (on a framebuffer when the kernel has none)")
		audioSock   = flag.String("audio-socket", "", "TECHO5's sound socket for the add-on: the game's sound goes there at unity and TECHO5 sets the level (-volume-db and -alsa-device are then unused)")
		volumeDB    = flag.Float64("volume-db", session.DefaultVolumeDB, "the game's sound level in dB, below 0 (default: TECHO5's lowest step)")
		debug       = flag.Bool("debug", false, "log at debug level")
		showVer     = flag.Bool("version", false, "print the version and exit")
	)
	flag.Parse()
	if *showVer {
		fmt.Println(version)
		return
	}
	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	// The log is on flash: Info is start, stop and errors only.
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})))

	if !display.ValidRotation(*rotate) {
		slog.Error("games: -rotate is 0, 90, 180 or 270", "got", *rotate)
		os.Exit(2)
	}
	if (*core == "") != (*content == "") {
		slog.Error("games: -core and -content go together")
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	slog.Info("games: starting", "version", version)
	defer slog.Info("games: stopped")

	rt := &runtime.Manager{Data: *dataDir, Source: runtime.HTTPSource{}}
	var ierr error
	if *reinstall {
		ierr = rt.Install(ctx)
	} else {
		ierr = rt.Ensure(ctx)
	}
	if ierr != nil {
		slog.Error("games: the runtime could not be installed", "err", ierr)
		os.Exit(1)
	}
	// The add-on's own cores (C64, N64), beside the program: TECHO5_ADDON_BIN under TECHO5, else the
	// program's folder.
	coreDir := os.Getenv("TECHO5_ADDON_BIN")
	if coreDir == "" {
		if exe, err := os.Executable(); err == nil {
			coreDir = filepath.Dir(exe)
		}
	}
	if linked, err := runtime.LinkCores(rt.Root(), coreDir); err != nil {
		slog.Warn("games: the add-on's own cores were not linked", "err", err)
	} else if !slices.Contains(linked, "vice_x64sc_libretro.so") || !slices.Contains(linked, "mupen64plus_next_libretro.so") {
		slog.Warn("games: the C64 or N64 core is missing beside the program", "dir", coreDir, "found", linked)
	} else {
		slog.Info("games: cores", "own", linked)
	}
	if *installOnly {
		return
	}

	info, err := display.Detect("/sys", "/dev", *rotate)
	if err != nil {
		slog.Error("games: no display", "err", err)
		os.Exit(1)
	}
	slog.Info("games: display", "kind", info.Kind, "width", info.Width, "height", info.Height, "rotation", info.Rotation)

	base := session.Config{
		Root: rt.Root(), Data: *dataDir, Core: *core, Content: *content,
		Display: info, UID: os.Getuid(), GID: os.Getgid(), VolumeDB: *volumeDB, ALSADevice: *alsaDev,
		ShmShim: useShmShim(*shmShim, info.Kind), AudioSocket: *audioSock,
		Tmp: os.Getenv(addonapi.EnvTmp),
	}
	if os.Getenv(addonapi.EnvSocket) != "" {
		// Started by TECHO5 as an add-on: the games open on a command or a tap, on the screen
		// TECHO5 lends it.
		runAddon(ctx, base, *restarts, *rotate)
		return
	}

	plan, err := session.Build(base)
	if err != nil {
		slog.Error("games: session", "err", err)
		os.Exit(1)
	}

	// Bench testing: TECHO5 is paused by hand, so the screen is free.
	sup := &session.Supervisor{MaxRestarts: *restarts}
	if err := sup.Run(ctx, plan); err != nil {
		slog.Error("games: session ended", "err", err)
		os.Exit(1)
	}
}

// useShmShim says whether to preload the shared memory shim: as asked, or on a framebuffer when the
// kernel was built without System V IPC (no /proc/sysvipc).
func useShmShim(mode string, kind display.Kind) bool {
	switch mode {
	case "on":
		return kind == display.FBDev
	case "off":
		return false
	}
	_, err := os.Stat("/proc/sysvipc")
	return kind == display.FBDev && os.IsNotExist(err)
}
