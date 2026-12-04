// Package session builds the environment and command lines of a RetroArch session (cage + RetroArch
// on DRM/KMS, or Xorg + RetroArch on the framebuffer) and supervises the processes.
package session

import (
	"fmt"
	"math"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/HuskerMinion/techo5-games/internal/display"
	"github.com/HuskerMinion/techo5-games/internal/pad"
	"github.com/HuskerMinion/techo5-games/internal/runtime"
	"github.com/HuskerMinion/techo5-games/internal/xkbshim"
)

// Config is what a session is built from.
type Config struct {
	Root     string // the runtime root
	Data     string // the add-on's data dir
	Display  display.Info
	Core     string // a libretro core (.so) to load; with Content, the game starts at once
	Content  string // a game file; with an empty Core or Content, RetroArch starts in its menu
	UID, GID int    // the add-on user, for seatd's group
	Group    string // the group's name for seatd; looked up from GID when empty
	// VolumeDB is the game's sound in dB, applied in software before the device, until TECHO5
	// mixes add-on sound itself. TECHO5 keeps the hardware level fixed and turns its own volume down
	// in software, so anything played around it is as loud as the hardware allows: -45 dB is
	// TECHO5's lowest step (3%) on a Show.
	VolumeDB float64
	// ShmShim gives RetroArch and Xorg System V shared memory from a preloaded shim, on a kernel
	// built without it (no /proc/sysvipc): X's MIT-SHM then carries frames instead of the socket.
	ShmShim bool
	// RotateCheck makes the rotation shim compare five frames, about 20 seconds in, with Xorg's own
	// rotation and log the result in Xorg.log, for debugging.
	RotateCheck bool
	// ExtraArgs are added to RetroArch's command line, for debugging.
	ExtraArgs []string
	// ALSADevice is the playback device the sound goes to (hw:0,0 on a Show, hw:0,23 on a Spot).
	ALSADevice string
	// AudioSocket is TECHO5's sound socket for the add-on (PanelLease.AudioSocket). When set, the
	// game's sound goes there at unity through the techo5 ALSA plugin (shim/alsa_techo5.c), and
	// TECHO5 sets the level: VolumeDB and ALSADevice are not used.
	AudioSocket string
	// Tmp is the add-on's own memory-only folder from TECHO5 (TECHO5_ADDON_TMP, tmp_mb in the
	// manifest); empty on a TECHO5 without one, and the shared /tmp is used.
	Tmp string
}

// Proc is one process to run.
type Proc struct {
	Name  string
	Argv  []string
	Env   []string // sorted KEY=value
	Ready string   // a path that appears when the process is ready; empty for none
	// Stdin gives the process a pipe as its standard input; the supervisor hands the write end to
	// Supervisor.OnStdin (cage passes its own stdin on to RetroArch).
	Stdin bool
}

// Plan is a session: Background processes run once for the whole session (seatd, Xorg), Main is
// restarted when it crashes, and After run to completion once Main is ready (wlr-randr).
type Plan struct {
	Background []Proc
	Main       Proc
	After      []Proc
	Files      map[string]string // path -> contents to write before starting
	Dirs       []string          // created 0700 before starting
	Fresh      []string          // tmpfs folders emptied (or created 0700) before starting
	Remove     []string          // removed before starting, if there
	// MainLog is a file Main writes its log to; its last lines go into the add-on's log when Main
	// crashes. Empty for none.
	MainLog string
}

func (c Config) runDir() string     { return filepath.Join(c.Data, "run") }
func (c Config) fontsConf() string  { return filepath.Join(c.Data, "fonts.conf") }
func (c Config) xkbShim() string    { return filepath.Join(c.Data, "xkbdir.so") }
func (c Config) shmShim() string    { return filepath.Join(c.Data, "sysvshm.so") }
func (c Config) rotateShim() string { return filepath.Join(c.Data, "rotate.so") }
func (c Config) alsaPlugin() string { return filepath.Join(c.Data, "libasound_module_pcm_techo5.so") }

// ShmDir is where the shim keeps shared memory segments: tmpfs, never the add-on's flash, and the
// session user's alone.
func (c Config) ShmDir() string { return fmt.Sprintf("/tmp/techo5-games-shm-%d", c.UID) }

// CacheDir holds everything RetroArch and Mesa cache or write besides game saves: tmpfs, so a session
// never writes to flash. It starts empty each session.
func (c Config) CacheDir() string {
	if c.Tmp != "" {
		return filepath.Join(c.Tmp, "cache")
	}
	return fmt.Sprintf("/tmp/techo5-games-cache-%d", c.UID)
}
func (c Config) xorgConf() string      { return filepath.Join(c.Data, "xorg.conf") }
func (c Config) rp(p ...string) string { return filepath.Join(append([]string{c.Root}, p...)...) }

// Env is the environment shared by every process, sorted.
func (c Config) Env() []string {
	env := map[string]string{
		"HOME":                  filepath.Join(c.Data, "home"),
		"PATH":                  strings.Join([]string{c.rp("usr/bin"), c.rp("bin"), c.rp("usr/sbin"), c.rp("sbin")}, ":"),
		"XDG_RUNTIME_DIR":       c.runDir(),
		"XDG_CACHE_HOME":        c.CacheDir(),
		"MESA_SHADER_CACHE_DIR": filepath.Join(c.CacheDir(), "mesa"),
		"LIBGL_DRIVERS_PATH":    c.rp("usr/lib/dri"),
		"GBM_BACKENDS_PATH":     c.rp("usr/lib/gbm"),
		"XKB_CONFIG_ROOT":       c.rp("usr/share/X11/xkb"),
		// libX11's locale files (its input method): it looks in /usr/share/X11/locale, not the
		// runtime's, and RetroArch's X video driver stops when the input method won't open.
		"XLOCALEDIR":      c.rp("usr/share/X11/locale"),
		"FONTCONFIG_FILE": c.fontsConf(),
		// RetroArch is built with Qt: should anything in it start Qt, the offscreen platform (the only
		// one kept, Trim) gives it an unseen window, where no platform at all aborted RetroArch.
		"QT_QPA_PLATFORM": "offscreen",
		"QT_PLUGIN_PATH":  c.rp("usr/lib/qt6/plugins"), // Qt's own is /usr/lib/qt6/plugins, outside the runtime
		// A fallback for anything the relocation missed: usr/lib/pulseaudio and usr/lib/libproxy are
		// libpulse's and libproxy's absolute RUNPATHs (libraries aren't relocated, only programs).
		"LD_LIBRARY_PATH": strings.Join([]string{c.rp("lib"), c.rp("usr/lib"), c.rp("usr/lib/pulseaudio"), c.rp("usr/lib/libproxy")}, ":"),
	}
	if c.Display.Kind == display.DRM {
		// No WAYLAND_DISPLAY here: cage would take it as a display to run inside. cage gives it to
		// RetroArch itself.
		// cage opens the display and input devices itself (the add-on's user has them while it holds
		// the screen): seatd's daemon only listens at /run/seatd.sock, which this user can't create.
		env["LIBSEAT_BACKEND"] = "noop"
		// No input devices until TECHO5 hands them over (libinput finds devices through udev, which
		// TECHO5 devices don't run): cage starts without them rather than stopping.
		env["WLR_LIBINPUT_NO_DEVICES"] = "1"
	} else {
		env["DISPLAY"] = ":0"
	}
	// Controllers: TECHO5 lends paired ones as /dev/input/eventN, readable by the add-on's user only
	// while it holds the screen. With no udev daemon on the device, SDL finds them by scanning
	// /dev/input itself and sees them come and go through inotify.
	env["SDL_JOYSTICK_DISABLE_UDEV"] = "1"
	env["SDL_GAMECONTROLLERCONFIG"] = ds4Generic
	// Panfrost offers OpenGL 3.1 on the Shows' Mali GPUs; the N64 core's renderer asks for a 3.3 core
	// context, and RetroArch crashes when it is refused. What it uses works when Mesa reports 3.3.
	env["MESA_GL_VERSION_OVERRIDE"] = "3.3"
	env["MESA_GLSL_VERSION_OVERRIDE"] = "330"
	out := make([]string, 0, len(env))
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

// RetroArchArgs are RetroArch's arguments: the config, then the core and game, or the menu.
func (c Config) RetroArchArgs() []string {
	args := []string{"--config", c.cfgPath()}
	args = append(args, c.ExtraArgs...)
	if c.Core != "" && c.Content != "" {
		return append(args, "-L", c.Core, c.Content)
	}
	return append(args, "--menu")
}

func (c Config) retroarchBin() string { return c.rp("usr/bin/retroarch") }
func (c Config) cfgPath() string      { return filepath.Join(c.Data, "retroarch.cfg") }

// overlayCfg and overlayPNG are the on-screen pad's files (internal/pad), written each start into Data:
// the cache folder is emptied after the files are written.
func (c Config) overlayCfg() string  { return filepath.Join(c.Data, "overlay.cfg") }
func (c Config) overlayPNG() string  { return filepath.Join(c.Data, pad.OverlayName) }
func (c Config) keyboardPNG() string { return filepath.Join(c.Data, pad.KeyboardOverlayName) }

// OverlayConfig is the overlay config with overlay first coming first (pad.OverlayCfg).
func (c Config) OverlayConfig(first int) string {
	return pad.OverlayCfg(c.overlayPNG(), c.keyboardPNG(), first)
}

// WriteOverlays rewrites the overlay config so overlay first comes first, for RetroArch's next load of
// its overlays. It is written only when it changes, and whole (renamed into place), so RetroArch never
// reads half of it.
func (c Config) WriteOverlays(first int) error {
	body := c.OverlayConfig(first)
	if old, err := os.ReadFile(c.overlayCfg()); err == nil && string(old) == body {
		return nil
	}
	tmp := c.overlayCfg() + ".new"
	if err := os.WriteFile(tmp, []byte(body), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, c.overlayCfg())
}
func (c Config) vpointer() string { return filepath.Join(c.Data, "vpointer") }
func (c Config) vinputX() string  { return filepath.Join(c.Data, "vinput-x") }
func (c Config) vinput() string   { return filepath.Join(c.Data, "vinput") }

// waylandSocket is the display cage makes in XDG_RUNTIME_DIR.
const waylandSocket = "wayland-0"

// PointerCommand is vpointer's command line and environment, for a running DRM session (cage).
// A framebuffer session (Xorg) has no virtual pointer: ok is false.
func (c Config) PointerCommand() (argv, env []string, ok bool) {
	if c.Display.Kind != display.DRM {
		return nil, nil, false
	}
	argv = []string{runtime.Loader(c.Root), "--library-path", runtime.LibPath(c.Root), c.vpointer()}
	return argv, append(c.Env(), "WAYLAND_DISPLAY="+waylandSocket), true
}

// InputsCommand is the command line and environment that pass the lent devices to a running session:
// vinput into cage on DRM, vinput-x into Xorg on a framebuffer; ok is false for any other display.
func (c Config) InputsCommand(paths []string) (argv, env []string, ok bool) {
	loader := []string{runtime.Loader(c.Root), "--library-path", runtime.LibPath(c.Root)}
	switch c.Display.Kind {
	case display.DRM:
		return append(append(loader, c.vinput()), paths...), append(c.Env(), "WAYLAND_DISPLAY=wayland-0"), true
	case display.FBDev:
		return append(append(loader, c.vinputX()), paths...), c.Env(), true // Env has DISPLAY
	}
	return nil, nil, false
}

// RetroArchConfig is retroarch.cfg. Nothing is written to flash during play except game saves and
// states: caches, screenshots and playlists are in CacheDir (tmpfs), the config is never saved back,
// and nothing defaults to a folder under HOME.
func RetroArchConfig(c Config) string {
	inputDriver := "x"
	if c.Display.Kind == display.DRM {
		inputDriver = "wayland"
	}
	cache := c.CacheDir()
	kv := []struct{ k, v string }{
		{"video_fullscreen", "true"},
		{"video_driver", "gl"},
		{"video_vsync", "true"},
		{"video_shader_enable", "false"},
		{"video_font_enable", "false"},
		{"menu_driver", "rgui"},
		// A is OK and B is Back, as on the pad's Nintendo layout (this build swaps them by default).
		{"menu_swap_ok_cancel_buttons", "false"},
		// RetroArch's Qt desktop window: there is no Qt display plugin, and starting it aborts RetroArch.
		{"desktop_menu_enable", "false"},
		{"ui_companion_enable", "false"},
		{"ui_companion_start_on_boot", "false"},
		{"menu_show_core_updater", "false"},
		{"menu_show_online_updater", "false"},
		{"notification_show_autoconfig", "false"},
		{"notification_show_config_override_load", "false"},
		{"notification_show_remap_load", "false"},
		{"notification_show_refresh_rate", "false"},
		{"notification_show_set_initial_disk", "false"},
		{"notification_show_fast_forward", "false"},
		{"notification_show_screenshot", "false"},
		{"notification_show_patch_applied", "false"},
		{"audio_driver", "alsa"},
		{"audio_device", ""},
		{"audio_latency", "64"},
		{"input_driver", inputDriver},
		{"input_joypad_driver", "sdl2"},
		// The runtime's controller profiles (button layouts by name): RetroArch's default folder is
		// under HOME, empty here.
		{"joypad_autoconfig_dir", c.rp("usr/share/libretro/autoconfig")},
		// A Bluetooth keyboard: Escape doesn't quit to TECHO5 (Back does), and letter and space keys
		// are never RetroArch's hotkeys (a slip would pause, rewind or reset a game). F1 is the menu,
		// F2/F4 save and load; the C64 has its own keys (KeyboardOverride).
		{"input_exit_emulator", "nul"},
		{"input_auto_game_focus", "0"},
		// Where RetroArch finds the per-core keyboard settings Build writes.
		{"rgui_config_directory", c.configDir()},
		{"pause_nonactive", "false"},
		{"config_save_on_exit", "false"},
		// One core options file for every core, on flash: written only when the player changes one.
		{"global_core_options", "true"},
		{"core_options_path", c.coreOptionsPath()},
		{"game_specific_options", "false"},
		{"history_list_enable", "false"},
		{"content_runtime_log", "false"},
		{"content_runtime_log_aggregate", "false"},
		{"autosave_interval", "0"},
		{"savestate_auto_save", "false"},
		{"savestate_auto_load", "false"},
		{"savestate_max_keep", "2"},
		{"network_remote_enable", "true"},
		{"network_remote_enable_user_p1", "true"},
		{"network_remote_base_port", "55400"},
		{"network_cmd_enable", "false"},
		{"stdin_cmd_enable", "true"},
		// RetroArch's log, in memory (the cache is tmpfs): after a crash its last lines go into the
		// add-on's log (Plan.MainLog).
		{"log_to_file", "true"},
		{"log_to_file_timestamp", "false"},
		{"log_dir", cache},
		{"log_verbosity", "true"},
		// The on-screen pad: drawn by RetroArch, display only (touches are read by the add-on).
		{"input_overlay_enable", "true"},
		{"input_overlay", c.overlayCfg()},
		{"input_overlay_opacity", "0.6"},
		{"input_overlay_hide_in_menu", "false"},
		// Read-only: the runtime's cores and their info files.
		{"libretro_directory", c.rp("usr/lib/libretro")},
		{"libretro_info_path", c.rp("usr/share/libretro/info")},
		// On flash: the player's own files; saves and states are what play writes.
		{"system_directory", filepath.Join(c.Data, "system")},
		{"savefile_directory", filepath.Join(c.Data, "saves")},
		{"savestate_directory", filepath.Join(c.Data, "states")},
		{"rgui_browser_directory", filepath.Join(c.Data, "games")},
		{"content_database_path", filepath.Join(c.Data, "database")},
		{"cheat_database_path", filepath.Join(c.Data, "cheats")},
		{"assets_directory", filepath.Join(c.Data, "assets")},
		// On tmpfs.
		{"cache_directory", cache},
		{"screenshot_directory", cache},
		{"playlist_directory", filepath.Join(cache, "playlists")},
		{"thumbnails_directory", filepath.Join(cache, "thumbnails")},
	}
	for _, k := range letterHotkeys {
		kv = append(kv, struct{ k, v string }{k, "nul"})
	}
	if c.Display.Kind != display.DRM {
		// A framebuffer has no GPU driver here: Mesa draws in software. Drawn on its own thread the
		// emulation no longer waits on each frame (with both, a Show 5 2nd gen went from 38 to 60 fps in GBA
		// racing), and without smoothing each pixel costs less (and pixel art stays sharp).
		kv = append(kv, struct{ k, v string }{"video_threaded", "true"}, struct{ k, v string }{"video_smooth", "false"})
	}
	var b strings.Builder
	b.WriteString("# Written by techo5-games at each start; changes here are lost.\n")
	for _, e := range kv {
		b.WriteString(e.k + " = \"" + e.v + "\"\n")
	}
	return b.String()
}

// ds4Generic is SDL's layout for PlayStation 4 pads (and 8BitDo pads in their PS4 mode) over
// Bluetooth on TECHO5's kernels, which have no Sony driver: the generic HID driver reports the
// buttons in the pad's own order (Square, Cross, Circle, Triangle, L1, R1, L2, R2, Share, Options, L3,
// R3, PS, touchpad as BTN_SOUTH and up), not the order SDL's built-in layout expects, so A and Y were
// swapped and A did nothing. Sticks: X/Y and Z/Rz; triggers also as Rx/Ry, read as buttons here.
var ds4Generic = func() string {
	const layout = ",PS4 Controller (generic HID),a:b1,b:b2,x:b0,y:b3,back:b8,guide:b12,start:b9," +
		"leftstick:b10,rightstick:b11,leftshoulder:b4,rightshoulder:b5,dpup:h0.1,dpdown:h0.4,dpleft:h0.8," +
		"dpright:h0.2,leftx:a0,lefty:a1,rightx:a2,righty:a5,lefttrigger:b6,righttrigger:b7,platform:Linux,"
	var lines []string
	for _, pid := range []string{"c405", "cc09"} { // DualShock 4 v1 and v2, little-endian
		lines = append(lines, "050000004c050000"+pid+"000000010000"+layout)
	}
	return strings.Join(lines, "\n")
}()

// letterHotkeys are RetroArch's hotkeys on letter, space and punctuation keys by default: off, so a
// keyboard types instead.
var letterHotkeys = []string{
	"input_toggle_fullscreen", "input_toggle_fast_forward", "input_hold_fast_forward", "input_shader_next",
	"input_shader_prev", "input_shader_toggle", "input_rewind", "input_movie_record_toggle", "input_pause_toggle",
	"input_frame_advance", "input_reset", "input_cheat_toggle", "input_cheat_index_plus", "input_cheat_index_minus",
	"input_slowmotion", "input_hold_slowmotion", "input_toggle_slowmotion", "input_netplay_flip_players",
	"input_netplay_game_watch", "input_ai_service", "input_toggle_vrr_runloop",
}

// c64Cores are the C64 cores' names (RetroArch's per-core settings folders).
var c64Cores = []string{"VICE x64sc", "VICE x64"}

func (c Config) configDir() string { return filepath.Join(c.Data, "config") }

// KeyboardOverride is the C64 cores' keyboard: the arrows are the joystick and Right Ctrl its fire
// button, and every other key, F1 to F8 too, is the C64's (no other key is a RetroPad button, so
// RetroArch passes it on). The menu is on F12 there; Back opens it too.
func KeyboardOverride() string {
	kv := [][2]string{
		{"input_player1_up", "up"}, {"input_player1_down", "down"},
		{"input_player1_left", "left"}, {"input_player1_right", "right"},
		{"input_player1_b", "rctrl"}, // the C64 core's fire button
	}
	// RetroArch's light gun has Start on Enter and Select on Right Shift by default, and a key bound
	// to any of player 1's controls never reaches the core: the C64's Return and Right Shift did not.
	for _, b := range []string{"a", "x", "y", "start", "select", "l", "r", "l2", "r2", "l3", "r3",
		"gun_start", "gun_select"} {
		kv = append(kv, [2]string{"input_player1_" + b, "nul"})
	}
	for _, k := range []string{"input_save_state", "input_load_state", "input_state_slot_increase",
		"input_state_slot_decrease", "input_screenshot", "input_audio_mute", "input_fps_toggle",
		"input_toggle_statistics", "input_desktop_menu_toggle", "input_osk_toggle", "input_grab_mouse_toggle",
		"input_volume_up", "input_volume_down", "input_game_focus_toggle"} {
		kv = append(kv, [2]string{k, "nul"})
	}
	kv = append(kv, [2]string{"input_menu_toggle", "f12"})
	var b strings.Builder
	b.WriteString("# Written by techo5-games at each start; changes here are lost.\n")
	for _, e := range kv {
		b.WriteString(e[0] + " = \"" + e[1] + "\"\n")
	}
	return b.String()
}

// transform is wlr-randr's name for a rotation.
func transform(rot int) string {
	switch rot {
	case 90, 180, 270:
		return strconv.Itoa(rot)
	}
	return "normal"
}

// xorgRotate is the fbdev driver's Rotate option for a rotation, or "".
func xorgRotate(rot int) string {
	switch rot {
	case 90:
		return "CW"
	case 180:
		return "UD"
	case 270:
		return "CCW"
	}
	return ""
}

// Build makes the plan for the configured display.
func Build(c Config) (Plan, error) {
	if c.Root == "" || c.Data == "" {
		return Plan{}, fmt.Errorf("session: Root and Data are required")
	}
	if c.AudioSocket != "" && !audioSocket.MatchString(c.AudioSocket) {
		return Plan{}, fmt.Errorf("session: audio socket %q: want an absolute path of letters, digits and ._-/ under 108 bytes", c.AudioSocket)
	}
	env := c.Env()
	p := Plan{
		Dirs: []string{c.runDir(), filepath.Join(c.Data, "home"), filepath.Join(c.Data, "system"), filepath.Join(c.Data, "saves"),
			filepath.Join(c.Data, "states"), filepath.Join(c.Data, "games")},
		Files:   map[string]string{c.fontsConf(): FontsConf(c), c.cfgPath(): RetroArchConfig(c), filepath.Join(c.Data, "home", ".asoundrc"): ASoundRC(c)},
		MainLog: filepath.Join(c.CacheDir(), "retroarch.log"), // RetroArchConfig: log_dir
		Fresh:   []string{c.CacheDir()},
	}
	w, h := c.Display.Visible()
	if w <= 0 || h <= 0 {
		w, h = 1280, 800 // size unknown: the layout is the same shape on any picture
	}
	img, err := pad.PNG(w, h)
	if err != nil {
		return Plan{}, fmt.Errorf("session: overlay: %w", err)
	}
	p.Files[c.overlayPNG()] = string(img)
	kimg, err := pad.KeyboardPNG(w, h)
	if err != nil {
		return Plan{}, fmt.Errorf("session: overlay: %w", err)
	}
	p.Files[c.keyboardPNG()] = string(kimg)
	// 0.1.0 drew the hidden controls with a transparent picture.
	p.Remove = append(p.Remove, filepath.Join(c.Data, "overlay-blank.png"))
	p.Files[c.overlayCfg()] = c.OverlayConfig(0)
	// The older Shows draw in software (RetroArchConfig); 0.1.0's values move once (coreOptionUpdates).
	marker := filepath.Join(c.Data, coreOptionsUpdated)
	_, err = os.Stat(marker)
	p.Files[c.coreOptionsPath()] = CoreOptions(readCoreOptions(c.coreOptionsPath()), c.Display.Kind != display.DRM, os.IsNotExist(err))
	p.Files[marker] = "1\n"
	for _, core := range c64Cores {
		p.Dirs = append(p.Dirs, filepath.Join(c.configDir(), core))
		p.Files[filepath.Join(c.configDir(), core, core+".cfg")] = KeyboardOverride()
	}
	if c.Display.Kind == display.DRM {
		p.Files[c.vpointer()] = xkbshim.VPointer // run through the loader: no execute bit needed
		p.Files[c.vinput()] = xkbshim.VInput
	}
	if c.AudioSocket != "" {
		p.Files[c.alsaPlugin()] = xkbshim.ALSAPlugin
	}
	switch c.Display.Kind {
	case display.DRM:
		argv := append([]string{c.rp("usr/bin/cage"), "-d", "--", c.retroarchBin()}, c.RetroArchArgs()...)
		p.Main = Proc{Name: "cage", Argv: argv, Env: env, Ready: filepath.Join(c.runDir(), "wayland-0"), Stdin: true}
		if c.Display.Rotation != 0 && c.Display.Connector != "" {
			p.After = []Proc{{
				Name: "wlr-randr",
				Argv: []string{c.rp("usr/bin/wlr-randr"), "--output", c.Display.Connector, "--transform", transform(c.Display.Rotation)},
				Env:  append(append([]string(nil), env...), "WAYLAND_DISPLAY=wayland-0"), // a client of cage's display
			}}
		}
	case display.FBDev:
		p.Files[c.vinputX()] = xkbshim.VInputX // run through the loader: no execute bit needed
		p.Files[c.xorgConf()] = XorgConf(c)
		p.Files[c.xkbShim()] = xkbshim.SO
		preload := c.xkbShim()
		if c.Display.Rotation != 0 {
			// Xorg turns each frame in software; this does it in tiles (rotate.c).
			p.Files[c.rotateShim()] = xkbshim.Rotate
			preload += ":" + c.rotateShim()
		}
		cenv := env
		if c.ShmShim {
			p.Files[c.shmShim()] = xkbshim.SysVShm
			p.Fresh = append(p.Fresh, c.ShmDir())
			preload += ":" + c.shmShim()
			cenv = append(append([]string(nil), env...), "LD_PRELOAD="+c.shmShim(), "TECHO5_SHM_DIR="+c.ShmDir())
			sort.Strings(cenv)
		}
		xenv := append(append([]string(nil), env...), "LD_PRELOAD="+preload, "TECHO5_XKB_BIN="+c.rp("usr/bin"))
		if c.ShmShim {
			xenv = append(xenv, "TECHO5_SHM_DIR="+c.ShmDir())
		}
		if c.RotateCheck {
			xenv = append(xenv, "TECHO5_ROTATE_CHECK=600") // about 20 seconds in: content on screen
		}
		sort.Strings(xenv)
		p.Background = []Proc{{
			Name: "Xorg",
			Argv: []string{
				c.rp("usr/libexec/Xorg"), ":0", "-config", c.xorgConf(), "-logfile", filepath.Join(c.CacheDir(), "Xorg.log"),
				"-nolisten", "tcp", "-noreset", "-novtswitch", "-sharevts", "-nocursor", "-xkbdir", c.rp("usr/share/X11/xkb"),
			},
			Env:   xenv, // the shim points Xorg's keymap compiler at the runtime's
			Ready: "/tmp/.X11-unix/X0",
		}}
		p.Main = Proc{Name: "retroarch", Argv: append([]string{c.retroarchBin()}, c.RetroArchArgs()...), Env: cenv, Stdin: true}
	default:
		return Plan{}, fmt.Errorf("session: unknown display kind %q", c.Display.Kind)
	}
	return p, nil
}

// alsaDevice is a device as ALSADevice may name it: hw:card,device, nothing that could add config.
var alsaDevice = regexp.MustCompile(`^hw:[0-9]{1,2},[0-9]{1,2}$`)

// audioSocket is a path AudioSocket may be: nothing that could add config to .asoundrc, and short
// enough for a Unix socket address.
var audioSocket = regexp.MustCompile(`^/[A-Za-z0-9._/-]{1,106}$`)

// DefaultVolumeDB is TECHO5's lowest volume step on a Show (paths_cronos.go: step 1 of 30 is -45 dB).
const DefaultVolumeDB = -45

// volumeDB is VolumeDB, or the default when it is 0 or above (never louder than unity).
func (c Config) volumeDB() float64 {
	if c.VolumeDB >= 0 {
		return DefaultVolumeDB
	}
	return c.VolumeDB
}

// ASoundRC makes ALSA's default device the playback device at the session's fixed level, in
// software (a route plugin's gain), and caps it at unity: the game can only be as loud as
// VolumeDB. The device is reached through plughw, which converts to the rate and format it takes (a
// Spot's codec takes only its own).
// With AudioSocket, the sound goes to TECHO5 at unity instead (see Config.AudioSocket).
func ASoundRC(c Config) string {
	if c.AudioSocket != "" && audioSocket.MatchString(c.AudioSocket) {
		return "# Written by techo5-games: the game's sound goes to TECHO5, which sets its level.\n" +
			"pcm_type.techo5 { lib \"" + c.alsaPlugin() + "\" }\n" +
			"pcm.!default {\n\ttype plug\n\tslave.pcm \"techo5\"\n}\n" +
			"pcm.techo5 {\n\ttype techo5\n\tsocket \"" + c.AudioSocket + "\"\n}\n"
	}
	db := c.volumeDB()
	g := strconv.FormatFloat(math.Pow(10, db/20), 'f', 6, 64)
	dev := c.ALSADevice
	if !alsaDevice.MatchString(dev) {
		dev = "hw:0,0"
	}
	return "# Written by techo5-games: the game's sound at a fixed " + strconv.FormatFloat(db, 'f', 1, 64) + " dB.\n" +
		"pcm.!default {\n\ttype plug\n\tslave.pcm \"techo5_quiet\"\n}\n" +
		"pcm.techo5_quiet {\n\ttype route\n\tslave { pcm \"plug" + dev + "\" channels 2 }\n" +
		"\tttable.0.0 " + g + "\n\tttable.1.1 " + g + "\n}\n" +
		"ctl.!default { type hw card 0 }\n"
}

// FontsConf points fontconfig at the runtime's fonts.
func FontsConf(c Config) string {
	return `<?xml version="1.0"?>
<!DOCTYPE fontconfig SYSTEM "fonts.dtd">
<fontconfig>
  <dir>` + c.rp("usr/share/fonts") + `</dir>
  <cachedir>` + filepath.Join(c.CacheDir(), "fontconfig") + `</cachedir>
</fontconfig>
`
}

// XorgConf is the generated xorg.conf for the fbdev driver.
func XorgConf(c Config) string {
	rot := ""
	if r := xorgRotate(c.Display.Rotation); r != "" {
		rot = "    Option \"Rotate\" \"" + r + "\"\n"
	}
	dev := c.Display.Device
	if dev == "" {
		dev = "/dev/fb0"
	}
	return `Section "Files"
    ModulePath "` + c.rp("usr/lib/xorg/modules") + `"
EndSection

Section "ServerFlags"
    Option "DontVTSwitch" "true"
    Option "BlankTime" "0"
    Option "StandbyTime" "0"
    Option "SuspendTime" "0"
    Option "OffTime" "0"
EndSection

Section "Device"
    Identifier "fb"
    Driver "fbdev"
    Option "fbdev" "` + dev + `"
` + rot + `EndSection

Section "Monitor"
    Identifier "panel"
EndSection

Section "Screen"
    Identifier "screen"
    Device "fb"
    Monitor "panel"
EndSection

Section "ServerLayout"
    Identifier "layout"
    Screen "screen"
EndSection
`
}

// groupName is the session's group as seatd's -g wants it: its name, from the system's group file;
// the number only when it has no name there.
func (c Config) groupName() string {
	if c.Group != "" {
		return c.Group
	}
	if g, err := user.LookupGroupId(strconv.Itoa(c.GID)); err == nil {
		return g.Name
	}
	return strconv.Itoa(c.GID)
}
