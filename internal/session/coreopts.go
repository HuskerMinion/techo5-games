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

// slowDefaults are added to coreOptionDefaults on boards that draw in software (the older Shows).
var slowDefaults = map[string]string{
	// The C64 core with an exact 1541 is about as fast as real hardware there even in warp, so a disk
	// took minutes to load; without it VICE reads the disk image's files at once. A game whose own fast
	// loader or copy protection needs the exact drive can have it back in the core's options.
	"vice_drive_true_emulation": "disabled",
}

// coreOptionUpdates are values 0.1.0 left in the file (RetroArch writes every option out), moved once
// to the new default: key -> old value. coreOptionsUpdated marks the file as moved.
var coreOptionUpdates = map[string]string{
	"vice_autoloadwarp":         "disabled",
	"vice_drive_true_emulation": "enabled",
}

const coreOptionsUpdated = "core-options-updated"

// CoreOptions is the core options file: what is there already, then each default not set in it (slow:
// with slowDefaults). RetroArch rewrites the file when the player changes an option, so a choice they
// made stays. update moves the values coreOptionUpdates names to the default, once (Build).
func CoreOptions(existing string, slow, update bool) string {
	defaults := map[string]string{}
	for k, v := range coreOptionDefaults {
		defaults[k] = v
	}
	if slow {
		for k, v := range slowDefaults {
			defaults[k] = v
		}
	}
	have := map[string]bool{}
	lines := strings.Split(existing, "\n")
	for i, line := range lines {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		have[k] = true
		if old, ok := coreOptionUpdates[k]; ok && update && strings.Trim(strings.TrimSpace(v), `"`) == old {
			if nv, ok := defaults[k]; ok && nv != old {
				lines[i] = k + ` = "` + nv + `"`
			}
		}
	}
	keys := make([]string, 0, len(defaults))
	for k := range defaults {
		if !have[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	out := strings.Join(lines, "\n")
	if out != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	for _, k := range keys {
		out += k + ` = "` + defaults[k] + `"` + "\n"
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
