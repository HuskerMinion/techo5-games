package main

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/HuskerMinion/techo5-games/internal/addon"
	"github.com/HuskerMinion/techo5/echod/pkg/addonapi"
)

// addon.json passes TECHO5's own checks of commands, settings and entities, and declares what the
// code answers.
func TestManifest(t *testing.T) {
	b, err := os.ReadFile("addon.json")
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		ID           string
		Capabilities []string
		Commands     []addonapi.Command
		Settings     addonapi.Settings
		Entities     []addonapi.Entity
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if err := addonapi.ValidCommands(m.Commands); err != nil {
		t.Error(err)
	}
	if len(m.Settings.Fields) > 0 {
		if err := m.Settings.Valid(); err != nil {
			t.Error(err)
		}
	}
	if m.ID != "techo5-games" {
		t.Errorf("id %q", m.ID)
	}
	if err := addonapi.ValidEntities(m.Entities); err != nil {
		t.Error(err)
	}
	names := addonapi.CommandNames(m.Commands)
	for _, c := range []string{addon.CmdOpen, addon.CmdBack, addon.CmdClose} {
		if !slices.Contains(names, c) {
			t.Errorf("command %s not declared", c)
		}
	}
	for _, e := range []string{addon.EntityShowing} {
		if _, ok := addonapi.FindEntity(m.Entities, e); !ok {
			t.Errorf("entity %s not declared", e)
		}
	}
	// As TECHO5's catalog checks it: each declaration with its capability, and only with it.
	has := func(c string) bool { return slices.Contains(m.Capabilities, c) }
	if has(addonapi.CapCommands) != (len(m.Commands) > 0) || has(addonapi.CapSettings) != (len(m.Settings.Fields) > 0) ||
		has(addonapi.CapEntities) != (len(m.Entities) > 0) {
		t.Error("commands, settings and entities each go with the capability of that name, and only with it")
	}
	for _, c := range []string{"commands", "entities", "screen", "panel"} {
		if !slices.Contains(m.Capabilities, c) {
			t.Errorf("capability %s missing", c)
		}
	}
	for _, c := range m.Capabilities {
		if !slices.Contains(addonapi.Capabilities, c) {
			t.Errorf("capability %s is not one TECHO5 knows", c)
		}
	}
}
