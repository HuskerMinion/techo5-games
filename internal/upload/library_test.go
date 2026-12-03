package upload

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeLibrary is a library folder on disk; Keep copies a file into a cache folder, as TECHO5 does.
type fakeLibrary struct {
	root, cache string
	state       string
	forgot      []string
	onKeep      func() // called before a keep copies, if set
}

func (f *fakeLibrary) Status(context.Context) (string, string) { return f.state, "NAS" }

func (f *fakeLibrary) List(_ context.Context, p, _ string) ([]LibraryEntry, string, error) {
	entries, err := os.ReadDir(filepath.Join(f.root, p))
	if err != nil {
		return nil, "", err
	}
	var out []LibraryEntry
	for _, e := range entries {
		fi, _ := e.Info()
		out = append(out, LibraryEntry{Name: e.Name(), Dir: e.IsDir(), Size: fi.Size()})
	}
	return out, "", nil
}

func (f *fakeLibrary) Keep(_ context.Context, p string) (string, error) {
	if f.state != "ok" {
		return "", errors.New("unreachable")
	}
	if f.onKeep != nil {
		f.onKeep()
	}
	b, err := os.ReadFile(filepath.Join(f.root, p))
	if err != nil {
		return "", err
	}
	dst := filepath.Join(f.cache, p)
	os.MkdirAll(filepath.Dir(dst), 0o755)
	return dst, os.WriteFile(dst, b, 0o444)
}

func (f *fakeLibrary) Forget(_ context.Context, p string) error {
	f.forgot = append(f.forgot, p)
	return os.Remove(filepath.Join(f.cache, p))
}

func newLibraryFixture(t *testing.T) (*fixture, *fakeLibrary, *http.Cookie) {
	t.Helper()
	f := newFixture(t)
	lib := &fakeLibrary{root: t.TempDir(), cache: t.TempDir(), state: "ok"}
	os.MkdirAll(filepath.Join(lib.root, "gba"), 0o755)
	os.WriteFile(filepath.Join(lib.root, "gba", "Space.gba"), []byte("gba game"), 0o644)
	os.WriteFile(filepath.Join(lib.root, "gba", "notes.txt"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(lib.root, "Cave (1).zip"), zipWith(t, "CAVE.D64"), 0o644)
	os.WriteFile(filepath.Join(lib.root, "Moon.z64"), []byte("n64"), 0o644)
	f.s.Library = lib
	return f, lib, f.login(t)
}

func get(t *testing.T, f *fixture, c *http.Cookie, target string) string {
	t.Helper()
	r := httptest.NewRequest("GET", target, nil)
	r.AddCookie(c)
	w := f.do(r)
	b, _ := io.ReadAll(w.Result().Body)
	return string(b)
}

// The library page lists folders and game files only, and a game put on the device is linked into
// its system's folder (a zip by the game inside it), listed as from the library, and marked in the
// library; removing it drops the link and asks the cache to forget it.
func TestLibraryPutOnDevice(t *testing.T) {
	f, lib, c := newLibraryFixture(t)
	top := get(t, f, c, "/library")
	if !strings.Contains(top, "gba/") || !strings.Contains(top, "Cave (1).zip") || strings.Contains(top, "notes.txt") {
		t.Fatalf("top page:\n%s", top)
	}
	if page := get(t, f, c, "/library?path=gba"); strings.Contains(page, "notes.txt") || !strings.Contains(page, "Space.gba") {
		t.Fatalf("gba page:\n%s", page)
	}
	for _, p := range []string{"gba/Space.gba", "Cave (1).zip"} {
		w := f.do(postForm("/library/keep", url.Values{"path": {p}}, c))
		if m := msgOf(w); !strings.HasPrefix(m, "Put ") {
			t.Fatalf("%s: %q", p, m)
		}
	}
	for _, link := range []string{"gba/Space.gba", "c64/Cave (1).zip"} {
		if fi, err := os.Lstat(filepath.Join(f.s.Dir, link)); err != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Errorf("%s: not a link (%v)", link, err)
		}
	}
	games := f.s.list()
	if len(games) != 2 || !games[0].Library || games[0].Missing {
		t.Fatalf("list %+v", games)
	}
	if page := get(t, f, c, "/library?path=gba"); !strings.Contains(page, "On the device") {
		t.Errorf("not marked:\n%s", page)
	}
	if w := f.do(postForm("/library/keep", url.Values{"path": {"gba/Space.gba"}}, c)); !strings.Contains(msgOf(w), "already") {
		t.Errorf("twice: %q", msgOf(w))
	}
	w := f.do(postForm("/delete", url.Values{"system": {"gba"}, "name": {"Space.gba"}}, c))
	if !strings.HasPrefix(msgOf(w), "Removed") || !slices.Equal(lib.forgot, []string{"gba/Space.gba"}) {
		t.Fatalf("remove: %q, forgot %v", msgOf(w), lib.forgot)
	}
	if _, err := os.Lstat(filepath.Join(f.s.Dir, "gba", "Space.gba")); err == nil {
		t.Error("the link stayed")
	}
	if g := f.s.libraryGames(); len(g) != 1 || g[0].Path != "Cave (1).zip" {
		t.Errorf("record %+v", g)
	}
}

// A system the device is too slow for is refused from the library too; a game whose kept copy left
// the cache is listed as missing, and comes back when the library is reachable again.
func TestLibraryWithoutAndRestore(t *testing.T) {
	f, lib, c := newLibraryFixture(t)
	f.s.Without = []string{"n64"}
	if w := f.do(postForm("/library/keep", url.Values{"path": {"Moon.z64"}}, c)); !strings.Contains(msgOf(w), "too slow") {
		t.Fatalf("n64: %q", msgOf(w))
	}
	f.do(postForm("/library/keep", url.Values{"path": {"gba/Space.gba"}}, c))
	os.Remove(filepath.Join(lib.cache, "gba", "Space.gba")) // the cache made room
	if g := f.s.list(); len(g) != 1 || !g[0].Missing {
		t.Fatalf("list %+v", g)
	}
	lib.state = "unreachable"
	f.s.RestoreLibrary(context.Background())
	if g := f.s.list(); !g[0].Missing {
		t.Fatal("restored while unreachable")
	}
	lib.state = "ok"
	f.s.RestoreLibrary(context.Background())
	if g := f.s.list(); g[0].Missing || g[0].Size != int64(len("gba game")) {
		t.Fatalf("not restored: %+v", g)
	}
}

// The main page says what to do for each library state.
func TestLibraryCard(t *testing.T) {
	f, lib, c := newLibraryFixture(t)
	for state, want := range map[string]string{
		"ok":          "Browse NAS",
		"unreachable": "can't be reached",
		"none":        "choose a library folder",
	} {
		lib.state = state
		if page := get(t, f, c, "/"); !strings.Contains(page, want) {
			t.Errorf("%s: no %q", state, want)
		}
	}
	f.s.Library = nil
	if page := get(t, f, c, "/"); strings.Contains(page, "Your library") {
		t.Error("a library card without a library")
	}
}

// A zip from the library with a big game inside is put on the device unpacked, as an upload is, and
// the cache may drop the zip; an upload with the name of a library game takes its place and its record.
func TestLibraryBigZipAndUploadOver(t *testing.T) {
	old := unpackOver
	unpackOver = 3 // zipWith's game is 4 bytes
	t.Cleanup(func() { unpackOver = old })
	f, lib, c := newLibraryFixture(t)
	os.WriteFile(filepath.Join(lib.root, "Big.zip"), zipWith(t, "Big.gba"), 0o644)
	if w := f.do(postForm("/library/keep", url.Values{"path": {"Big.zip"}}, c)); !strings.HasPrefix(msgOf(w), "Put Big.gba") {
		t.Fatalf("big zip: %q", msgOf(w))
	}
	if fi, err := os.Lstat(filepath.Join(f.s.Dir, "gba", "Big.gba")); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("not unpacked: %v", err)
	}
	if !slices.Contains(lib.forgot, "Big.zip") || len(f.s.libraryGames()) != 0 {
		t.Errorf("forgot %v, record %+v", lib.forgot, f.s.libraryGames())
	}
	f.do(postForm("/library/keep", url.Values{"path": {"gba/Space.gba"}}, c))
	if w := f.do(uploadReq(t, c, map[string][]byte{"Space.gba": []byte("my own")})); !strings.HasPrefix(msgOf(w), "Added") {
		t.Fatalf("upload: %q", msgOf(w))
	}
	if len(f.s.libraryGames()) != 0 {
		t.Errorf("stale record %+v", f.s.libraryGames())
	}
	if b, _ := os.ReadFile(filepath.Join(f.s.Dir, "gba", "Space.gba")); string(b) != "my own" {
		t.Errorf("upload not in place: %q", b)
	}
}

// A game removed while the restore keeps it again stays removed: the restore neither re-links it
// nor writes back an old record.
func TestLibraryRemoveDuringRestore(t *testing.T) {
	f, lib, c := newLibraryFixture(t)
	f.do(postForm("/library/keep", url.Values{"path": {"gba/Space.gba"}}, c))
	os.Remove(filepath.Join(lib.cache, "gba", "Space.gba")) // the cache made room
	lib.onKeep = func() {
		lib.onKeep = nil
		f.do(postForm("/delete", url.Values{"system": {"gba"}, "name": {"Space.gba"}}, c))
	}
	f.s.RestoreLibrary(context.Background())
	if _, err := os.Lstat(filepath.Join(f.s.Dir, "gba", "Space.gba")); err == nil {
		t.Error("the removed game came back")
	}
	if g := f.s.libraryGames(); len(g) != 0 {
		t.Errorf("record %+v", g)
	}
	if n := len(slices.DeleteFunc(slices.Clone(lib.forgot), func(p string) bool { return p != "gba/Space.gba" })); n != 2 {
		t.Errorf("the copy kept again was not forgotten: %v", lib.forgot)
	}
}

// A game the library gave but that could not be put on the device is forgotten again, so no copy
// stays in the cache with nothing to remove it; dot files (macOS's ._ files) are neither listed nor
// taken; an empty folder still has its way up.
func TestLibraryForgetsWhatItCannotPlace(t *testing.T) {
	f, lib, c := newLibraryFixture(t)
	os.WriteFile(filepath.Join(lib.root, "Broken.zip"), []byte("not a zip"), 0o644)
	os.WriteFile(filepath.Join(lib.root, "._Space.gba"), []byte("x"), 0o644)
	os.MkdirAll(filepath.Join(lib.root, "empty"), 0o755)
	if w := f.do(postForm("/library/keep", url.Values{"path": {"Broken.zip"}}, c)); strings.HasPrefix(msgOf(w), "Put") {
		t.Fatalf("broken zip: %q", msgOf(w))
	}
	if !slices.Contains(lib.forgot, "Broken.zip") {
		t.Errorf("not forgotten: %v", lib.forgot)
	}
	if w := f.do(postForm("/library/keep", url.Values{"path": {"._Space.gba"}}, c)); strings.HasPrefix(msgOf(w), "Put") {
		t.Errorf("dot file taken: %q", msgOf(w))
	}
	if page := get(t, f, c, "/library"); strings.Contains(page, "._Space") {
		t.Error("dot file listed")
	}
	if page := get(t, f, c, "/library?path=empty"); !strings.Contains(page, "Up one folder") {
		t.Error("no way up from an empty folder")
	}
}
