package runtime

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// The cores Alpine does not package (Commodore 64, Nintendo 64) come with the add-on as extra files,
// pinned by the catalog and installed read-only beside the program (TECHO5_ADDON_BIN). RetroArch reads
// cores from one folder, the runtime's, so each is linked in there.

// coresDir is the runtime's libretro folder under a root.
func coresDir(root string) string { return filepath.Join(root, "usr", "lib", "libretro") }

// LinkCores links each *_libretro.so in dir into the runtime's core folder, replacing a link or file
// of that name that is not already it. It returns the cores linked.
func LinkCores(root, dir string) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(coresDir(root), 0o755); err != nil {
		return nil, err
	}
	var linked []string
	for _, e := range ents {
		name := e.Name()
		if !strings.HasSuffix(name, "_libretro.so") || e.IsDir() {
			continue
		}
		src, dst := filepath.Join(dir, name), filepath.Join(coresDir(root), name)
		if cur, err := os.Readlink(dst); err == nil && cur == src {
			linked = append(linked, name)
			continue
		}
		if err := os.Remove(dst); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return linked, err
		}
		if err := os.Symlink(src, dst); err != nil {
			return linked, err
		}
		linked = append(linked, name)
	}
	return linked, nil
}
