package runtime

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestLinkCores(t *testing.T) {
	root, bin := t.TempDir(), t.TempDir()
	for _, n := range []string{"vice_x64sc_libretro.so", "mupen64plus_next_libretro.so", "techo5-games", "addon.json"} {
		os.WriteFile(filepath.Join(bin, n), []byte(n), 0o644)
	}
	os.MkdirAll(coresDir(root), 0o755)
	// A stale copy (an older install, or put there by hand) is replaced by the link.
	os.WriteFile(filepath.Join(coresDir(root), "vice_x64sc_libretro.so"), []byte("old"), 0o644)
	for range 2 { // twice: the second finds them linked
		got, err := LinkCores(root, bin)
		slices.Sort(got)
		if err != nil || !slices.Equal(got, []string{"mupen64plus_next_libretro.so", "vice_x64sc_libretro.so"}) {
			t.Fatalf("got %v %v", got, err)
		}
	}
	if l, err := os.Readlink(filepath.Join(coresDir(root), "vice_x64sc_libretro.so")); err != nil || l != filepath.Join(bin, "vice_x64sc_libretro.so") {
		t.Fatalf("link %q %v", l, err)
	}
	if _, err := os.Lstat(filepath.Join(coresDir(root), "techo5-games")); err == nil {
		t.Error("the program was linked as a core")
	}
}
