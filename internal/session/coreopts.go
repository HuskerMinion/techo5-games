package session

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// coreOptionDefaults are the cores' options the touch pad needs, set when the player has not set them.
var coreOptionDefaults = map[string]string{
	// Commodore 64: games ask for RUN/STOP, F1 and Return, and some read the joystick in port 1, not
	// port 2. Start, L, R and Y are free on a C64 joystick.
	"vice_mapper_start": "RETROK_ESCAPE",
	"vice_mapper_y":     "SWITCH_JOYPORT",
	"vice_mapper_l":     "RETROK_F1",
	"vice_mapper_r":     "RETROK_RETURN",
	// The C64 core's own keyboard hotkeys: Right Ctrl is the keyboard's fire button and F12 the menu
	// (KeyboardOverride), and End would reset the C64 on a slip. Y on the pad switches the port.
	"vice_mapper_joyport_switch": "---",
	"vice_mapper_statusbar":      "---",
	"vice_mapper_reset":          "---",
	// Disks and tapes load at full speed (warp while the drive or tape runs, sound muted meanwhile):
	// at a real 1541's speed a game takes minutes to load, longer on a slow Show.
	"vice_autoloadwarp": "mute",
}

func (c Config) coreOptionsPath() string { return filepath.Join(c.Data, "core-options.cfg") }

// CoreOptions is the core options file: what is there already, then each default not set in it.
// RetroArch rewrites the file when the player changes an option, so a choice they made stays.
func CoreOptions(existing string) string {
	have := map[string]bool{}
	for _, line := range strings.Split(existing, "\n") {
		if k, _, ok := strings.Cut(line, "="); ok {
			have[strings.TrimSpace(k)] = true
		}
	}
	keys := make([]string, 0, len(coreOptionDefaults))
	for k := range coreOptionDefaults {
		if !have[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	out := existing
	if out != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	for _, k := range keys {
		out += k + ` = "` + coreOptionDefaults[k] + `"` + "\n"
	}
	return out
}

func readCoreOptions(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(b)
}
