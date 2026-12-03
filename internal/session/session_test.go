package session

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/HuskerMinion/techo5-games/internal/display"
)

func drmCfg() Config {
	return Config{
		Root: "/d/runtime", Data: "/d", GID: 1234,
		Display: display.Info{Kind: display.DRM, Width: 800, Height: 1280, Rotation: 270, Connector: "DSI-1"},
	}
}

func TestEnvGolden(t *testing.T) {
	want := []string{
		"FONTCONFIG_FILE=/d/fonts.conf",
		"GBM_BACKENDS_PATH=/d/runtime/usr/lib/gbm",
		"HOME=/d/home",
		"LD_LIBRARY_PATH=/d/runtime/lib:/d/runtime/usr/lib:/d/runtime/usr/lib/pulseaudio:/d/runtime/usr/lib/libproxy",
		"LIBGL_DRIVERS_PATH=/d/runtime/usr/lib/dri",
		"LIBSEAT_BACKEND=noop",
		"MESA_GLSL_VERSION_OVERRIDE=330",
		"MESA_GL_VERSION_OVERRIDE=3.3",
		"MESA_SHADER_CACHE_DIR=/tmp/techo5-games-cache-0/mesa",
		"PATH=/d/runtime/usr/bin:/d/runtime/bin:/d/runtime/usr/sbin:/d/runtime/sbin",
		"QT_PLUGIN_PATH=/d/runtime/usr/lib/qt6/plugins",
		"QT_QPA_PLATFORM=offscreen",
		"SDL_GAMECONTROLLERCONFIG=" + ds4Generic,
		"SDL_JOYSTICK_DISABLE_UDEV=1",
		"WLR_LIBINPUT_NO_DEVICES=1",
		"XDG_CACHE_HOME=/tmp/techo5-games-cache-0",
		"XDG_RUNTIME_DIR=/d/run",
		"XKB_CONFIG_ROOT=/d/runtime/usr/share/X11/xkb",
		"XLOCALEDIR=/d/runtime/usr/share/X11/locale",
	}
	if got := drmCfg().Env(); !slices.Equal(got, want) {
		t.Fatalf("got\n%s", strings.Join(got, "\n"))
	}
}

func TestCacheInAddonTmp(t *testing.T) {
	c := drmCfg()
	c.Tmp = "/run/techo5-addons/techo5-games/tmp"
	if got := c.CacheDir(); got != "/run/techo5-addons/techo5-games/tmp/cache" {
		t.Fatalf("CacheDir = %q", got)
	}
	env := c.Env()
	for _, w := range []string{"XDG_CACHE_HOME=" + c.CacheDir(), "MESA_SHADER_CACHE_DIR=" + c.CacheDir() + "/mesa"} {
		if !slices.Contains(env, w) {
			t.Errorf("env lacks %s", w)
		}
	}
	if cfg := RetroArchConfig(c); !strings.Contains(cfg, `cache_directory = "`+c.CacheDir()+`"`+"\n") {
		t.Errorf("retroarch.cfg does not cache in the add-on's tmp")
	}
}

func TestDRMPlan(t *testing.T) {
	p, err := Build(drmCfg())
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Background) != 0 {
		t.Fatalf("no background process on DRM: %+v", p.Background)
	}
	want := []string{"/d/runtime/usr/bin/cage", "-d", "--", "/d/runtime/usr/bin/retroarch", "--config", "/d/retroarch.cfg", "--menu"}
	if !slices.Equal(p.Main.Argv, want) {
		t.Fatalf("got\n%s", strings.Join(p.Main.Argv, "\n"))
	}
	if len(p.After) != 1 || strings.Join(p.After[0].Argv, " ") != "/d/runtime/usr/bin/wlr-randr --output DSI-1 --transform 270" {
		t.Fatalf("after: %+v", p.After)
	}
	if !p.Main.Stdin {
		t.Error("no stdin pipe")
	}
	if p.Main.Ready != "/d/run/wayland-0" {
		t.Fatal(p.Main.Ready)
	}
}

func TestNoRotationNoRandr(t *testing.T) {
	c := drmCfg()
	c.Display.Rotation = 0
	p, _ := Build(c)
	if len(p.After) != 0 {
		t.Fatal("wlr-randr without rotation")
	}
}

func TestFBPlan(t *testing.T) {
	c := Config{Root: "/d/runtime", Data: "/d", Core: "/c/x.so", Content: "/g/y.nes",
		Display: display.Info{Kind: display.FBDev, Width: 1024, Height: 600, Rotation: 0, Device: "/dev/fb0"}}
	p, err := Build(c)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Background) != 1 || p.Background[0].Name != "Xorg" || !slices.Contains(p.Background[0].Argv, "-novtswitch") {
		t.Fatalf("%+v", p.Background)
	}
	want := []string{"/d/runtime/usr/bin/retroarch", "--config", "/d/retroarch.cfg", "-L", "/c/x.so", "/g/y.nes"}
	if !slices.Equal(p.Main.Argv, want) {
		t.Fatalf("got\n%s", strings.Join(p.Main.Argv, "\n"))
	}
	if !slices.Contains(p.Main.Env, "DISPLAY=:0") {
		t.Fatal("no DISPLAY")
	}
}

func TestXorgConfGolden(t *testing.T) {
	c := Config{Root: "/d/runtime", Data: "/d", Display: display.Info{Kind: display.FBDev, Width: 800, Height: 1280, Rotation: 270, Device: "/dev/fb0"}}
	got := XorgConf(c)
	for _, w := range []string{
		`ModulePath "/d/runtime/usr/lib/xorg/modules"`, `Option "DontVTSwitch" "true"`, `Option "BlankTime" "0"`,
		`Driver "fbdev"`, `Option "fbdev" "/dev/fb0"`, `Option "Rotate" "CCW"`,
	} {
		if !strings.Contains(got, w) {
			t.Errorf("xorg.conf lacks %s", w)
		}
	}
	c.Display.Rotation = 0
	if strings.Contains(XorgConf(c), "Rotate") {
		t.Error("Rotate set for 0")
	}
}

func TestFontsConf(t *testing.T) {
	got := FontsConf(drmCfg())
	if !strings.Contains(got, "<dir>/d/runtime/usr/share/fonts</dir>") || !strings.Contains(got, "<cachedir>/tmp/techo5-games-cache-0/fontconfig</cachedir>") {
		t.Fatal(got)
	}
}

// The browser's sound is at a fixed, low level in software, never louder than asked; a level of 0 or
// above is taken as the default.
func TestTheSoundIsKeptLow(t *testing.T) {
	c := drmCfg()
	got := ASoundRC(c)
	for _, want := range []string{"pcm.!default", "type route", `pcm "plughw:0,0"`, "ttable.0.0 0.005623", "ttable.1.1 0.005623", "-45.0 dB"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	c.VolumeDB = 6
	if !strings.Contains(ASoundRC(c), "0.005623") {
		t.Error("a level above 0 dB was taken")
	}
	c.VolumeDB = -30
	if !strings.Contains(ASoundRC(c), "0.031623") {
		t.Error("-30 dB")
	}
	if p, err := Build(drmCfg()); err != nil || p.Files["/d/home/.asoundrc"] == "" {
		t.Error("the session does not write it")
	}
}

// The sound goes to the device asked for, and only to one named plainly.
func TestTheSoundDevice(t *testing.T) {
	c := drmCfg()
	c.ALSADevice = "hw:0,23"
	if !strings.Contains(ASoundRC(c), `pcm "plughw:0,23"`) {
		t.Error("hw:0,23 not used")
	}
	c.ALSADevice = `hw:0,0" } pcm.evil { type file`
	if got := ASoundRC(c); strings.Contains(got, "evil") || !strings.Contains(got, `pcm "plughw:0,0"`) {
		t.Errorf("a device that adds config was taken:\n%s", got)
	}
}

// On a framebuffer, Xorg gets the keymap shim, and nothing else does.
func TestXorgGetsTheKeymapShim(t *testing.T) {
	c := drmCfg()
	c.Display = display.Info{Kind: display.FBDev, Width: 480, Height: 480, Device: "/dev/fb0"}
	p, err := Build(c)
	if err != nil {
		t.Fatal(err)
	}
	if p.Files["/d/xkbdir.so"] == "" {
		t.Fatal("the shim is not written")
	}
	x := strings.Join(p.Background[0].Env, " ")
	if !strings.Contains(x, "LD_PRELOAD=/d/xkbdir.so") || !strings.Contains(x, "TECHO5_XKB_BIN="+c.rp("usr/bin")) {
		t.Errorf("Xorg env: %s", x)
	}
	if !slices.Contains(p.Background[0].Argv, "-nocursor") {
		t.Error("Xorg shows a mouse pointer")
	}
	if strings.Contains(strings.Join(p.Main.Env, " "), "LD_PRELOAD") {
		t.Error("retroarch gets the shim")
	}
}

// With the shm shim, Xorg preloads both shims and Chromium the shm one, both pointed at the same tmpfs
// folder, which the plan empties; without it, RetroArch preloads nothing.
func TestShmShim(t *testing.T) {
	c := drmCfg()
	c.UID = 65534
	c.Display = display.Info{Kind: display.FBDev, Width: 480, Height: 960, Device: "/dev/fb0"}
	c.ShmShim = true
	p, err := Build(c)
	if err != nil {
		t.Fatal(err)
	}
	if p.Files["/d/sysvshm.so"] == "" || !slices.Equal(p.Fresh, []string{"/tmp/techo5-games-cache-65534", "/tmp/techo5-games-shm-65534"}) {
		t.Fatalf("shim %d bytes, fresh %q", len(p.Files["/d/sysvshm.so"]), p.Fresh)
	}
	x := strings.Join(p.Background[0].Env, " ")
	m := strings.Join(p.Main.Env, " ")
	for _, want := range []string{"LD_PRELOAD=/d/xkbdir.so:/d/sysvshm.so", "TECHO5_SHM_DIR=/tmp/techo5-games-shm-65534"} {
		if !strings.Contains(x, want) {
			t.Errorf("Xorg env lacks %s", want)
		}
	}
	for _, want := range []string{"LD_PRELOAD=/d/sysvshm.so", "TECHO5_SHM_DIR=/tmp/techo5-games-shm-65534"} {
		if !strings.Contains(m, want) {
			t.Errorf("RetroArch env lacks %s", want)
		}
	}
	c.ShmShim = false
	p, _ = Build(c)
	if strings.Contains(strings.Join(p.Main.Env, " "), "LD_PRELOAD") || !slices.Equal(p.Fresh, []string{"/tmp/techo5-games-cache-65534"}) {
		t.Error("shim used while off")
	}
}

// A rotated framebuffer session preloads the rotation shim into Xorg; an unrotated one does not.
func TestRotateShim(t *testing.T) {
	c := drmCfg()
	c.Display = display.Info{Kind: display.FBDev, Width: 800, Height: 1280, Device: "/dev/fb0", Rotation: 90}
	p, _ := Build(c)
	if p.Files["/d/rotate.so"] == "" || !strings.Contains(strings.Join(p.Background[0].Env, " "), "LD_PRELOAD=/d/xkbdir.so:/d/rotate.so") {
		t.Errorf("rotated: Xorg env %v", p.Background[0].Env)
	}
	c.Display.Rotation = 0
	p, _ = Build(c)
	if strings.Contains(strings.Join(p.Background[0].Env, " "), "rotate.so") {
		t.Error("unrotated session preloads the rotation shim")
	}
}

func TestAudioSocket(t *testing.T) {
	c := drmCfg()
	c.ALSADevice, c.AudioSocket = "hw:0,23", "/run/techo5-addons/techo5-games/audio.sock"
	p, err := Build(c)
	if err != nil {
		t.Fatal(err)
	}
	rc := p.Files["/d/home/.asoundrc"]
	for _, want := range []string{
		`pcm_type.techo5 { lib "` + c.alsaPlugin() + `" }`,
		`slave.pcm "techo5"`,
		`socket "/run/techo5-addons/techo5-games/audio.sock"`,
	} {
		if !strings.Contains(rc, want) {
			t.Errorf(".asoundrc lacks %q:\n%s", want, rc)
		}
	}
	if strings.Contains(rc, "hw:") || strings.Contains(rc, "ttable") {
		t.Errorf("TECHO5 sets the level, so no device or gain in .asoundrc:\n%s", rc)
	}
	if p.Files[c.alsaPlugin()] == "" {
		t.Error("the plugin is not written")
	}

	for _, bad := range []string{"run/x.sock", "/run/a\"\n pcm.evil {", "/run/" + strings.Repeat("a", 110)} {
		c.AudioSocket = bad
		if _, err := Build(c); err == nil {
			t.Errorf("audio socket %q accepted", bad)
		}
		if strings.Contains(ASoundRC(c), "evil") || strings.Contains(ASoundRC(c), "techo5 {") {
			t.Errorf("audio socket %q reached .asoundrc", bad)
		}
	}
}

func TestRetroArchConfig(t *testing.T) {
	c := drmCfg()
	cfg := RetroArchConfig(c)
	for _, w := range []string{
		`video_fullscreen = "true"`, `video_driver = "gl"`, `menu_driver = "rgui"`, `audio_driver = "alsa"`, `audio_device = ""`,
		`config_save_on_exit = "false"`, `stdin_cmd_enable = "true"`, `network_remote_enable = "true"`, `network_remote_base_port = "55400"`,
		`input_driver = "wayland"`, `libretro_directory = "/d/runtime/usr/lib/libretro"`, `libretro_info_path = "/d/runtime/usr/share/libretro/info"`,
		`savefile_directory = "/d/saves"`, `savestate_directory = "/d/states"`, `system_directory = "/d/system"`, `rgui_browser_directory = "/d/games"`,
		`cache_directory = "/tmp/techo5-games-cache-0"`, `screenshot_directory = "/tmp/techo5-games-cache-0"`,
		`playlist_directory = "/tmp/techo5-games-cache-0/playlists"`, `history_list_enable = "false"`, `savestate_auto_save = "false"`,
		`input_overlay_enable = "true"`, `input_overlay = "/d/overlay.cfg"`, `input_overlay_opacity = "0.6"`, `input_overlay_hide_in_menu = "false"`,
		`network_remote_enable_user_p1 = "true"`, `input_joypad_driver = "sdl2"`,
		`menu_swap_ok_cancel_buttons = "false"`, `desktop_menu_enable = "false"`, `ui_companion_enable = "false"`, `ui_companion_start_on_boot = "false"`,
	} {
		if !strings.Contains(cfg, w+"\n") {
			t.Errorf("retroarch.cfg lacks %s", w)
		}
	}
	c.Display = display.Info{Kind: display.FBDev, Device: "/dev/fb0"}
	if !strings.Contains(RetroArchConfig(c), `input_driver = "x"`) {
		t.Error("FBDev input driver")
	}
	p, err := Build(c)
	if err != nil {
		t.Fatal(err)
	}
	if p.Files["/d/retroarch.cfg"] != RetroArchConfig(c) || !slices.Contains(p.Fresh, "/tmp/techo5-games-cache-0") {
		t.Error("config not written or cache dir not fresh")
	}
	if !strings.HasPrefix(p.Files["/d/overlay.png"], "\x89PNG") || !strings.Contains(p.Files["/d/overlay.cfg"], `overlay0_overlay = "/d/overlay.png"`) {
		t.Error("overlay files not written")
	}
	if !slices.Contains(p.Main.Env, "MESA_SHADER_CACHE_DIR=/tmp/techo5-games-cache-0/mesa") {
		t.Error("mesa cache not on tmpfs")
	}
}

func TestRetroArchArgs(t *testing.T) {
	c := drmCfg()
	c.Core = "/c/x.so"
	if got := strings.Join(c.RetroArchArgs(), " "); got != "--config /d/retroarch.cfg --menu" {
		t.Errorf("core without content: %s", got)
	}
	c.Content = "/g/y.nes"
	if got := strings.Join(c.RetroArchArgs(), " "); got != "--config /d/retroarch.cfg -L /c/x.so /g/y.nes" {
		t.Errorf("core and content: %s", got)
	}
}

func TestCoreOptionsKeepThePlayers(t *testing.T) {
	got := CoreOptions(`vice_mapper_start = "RETROK_SPACE"`+"\nmgba_x = \"1\"", false, true)
	if !strings.HasPrefix(got, `vice_mapper_start = "RETROK_SPACE"`+"\nmgba_x = \"1\"\n") {
		t.Fatalf("lost the player's options:\n%s", got)
	}
	if strings.Count(got, "vice_mapper_start") != 1 || !strings.Contains(got, `vice_mapper_l = "RETROK_F1"`+"\n") {
		t.Fatalf("defaults wrong:\n%s", got)
	}
	if again := CoreOptions(got, false, true); again != got {
		t.Fatalf("not stable:\n%s", again)
	}
	if fresh := CoreOptions("", false, true); !strings.Contains(fresh, `vice_mapper_start = "RETROK_ESCAPE"`) {
		t.Fatalf("fresh:\n%s", fresh)
	}
}

// On a slow board the C64's exact drive is off by default; 0.1.0's written-out values move once to the
// new defaults, and a player's own choice after that stays.
func TestCoreOptionsUpdate(t *testing.T) {
	old := "vice_autoloadwarp = \"disabled\"\nvice_drive_true_emulation = \"enabled\"\n"
	got := CoreOptions(old, true, true)
	for _, w := range []string{`vice_autoloadwarp = "mute"`, `vice_drive_true_emulation = "disabled"`} {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in %q", w, got)
		}
	}
	if kept := CoreOptions(old, true, false); kept != old+"vice_mapper_joyport_switch = \"---\"\nvice_mapper_l = \"RETROK_F1\"\nvice_mapper_r = \"RETROK_RETURN\"\nvice_mapper_reset = \"---\"\nvice_mapper_start = \"RETROK_ESCAPE\"\nvice_mapper_statusbar = \"---\"\nvice_mapper_y = \"SWITCH_JOYPORT\"\n" {
		t.Errorf("changed without update: %q", kept)
	}
	if fast := CoreOptions(old, false, true); !strings.Contains(fast, `vice_drive_true_emulation = "enabled"`) {
		t.Errorf("a fast board lost the exact drive: %q", fast)
	}
	if fresh := CoreOptions("", true, false); !strings.Contains(fresh, `vice_drive_true_emulation = "disabled"`) {
		t.Errorf("fresh slow: %q", fresh)
	}
}

// After a crash the last lines of RetroArch's log are what is said; a missing file says nothing.
func TestLastLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "retroarch.log")
	var b strings.Builder
	for i := range 100 {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := lastLines(path, 3); got != "line 97\nline 98\nline 99" {
		t.Errorf("got %q", got)
	}
	if got := lastLines(filepath.Join(t.TempDir(), "none"), 3); got != "" {
		t.Errorf("missing file: %q", got)
	}
	if got := lastLines("", 3); got != "" {
		t.Errorf("no path: %q", got)
	}
}

// Each key is written once: RetroArch keeps the first of two, so a later line would not count.
func TestRetroArchConfigNoDuplicates(t *testing.T) {
	fb := drmCfg()
	fb.Display = display.Info{Kind: display.FBDev, Width: 480, Height: 960, Rotation: 90, Device: "/dev/fb0"}
	for _, c := range []Config{drmCfg(), fb} {
		seen := map[string]bool{}
		for _, line := range strings.Split(RetroArchConfig(c), "\n") {
			k, _, ok := strings.Cut(line, " = ")
			if !ok {
				continue
			}
			if seen[k] {
				t.Errorf("%s written twice", k)
			}
			seen[k] = true
		}
	}
}
