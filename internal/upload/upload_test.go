package upload

import (
	"archive/zip"
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fixture struct {
	s    *Server
	h    http.Handler
	free uint64
}

func newFixture(t *testing.T) *fixture {
	f := &fixture{free: 1 << 40}
	f.s = &Server{Dir: t.TempDir(), Reserve: 100 << 20}
	f.s.free = func(string) (uint64, error) { return f.free, nil }
	f.h = f.s.Handler()
	t.Cleanup(f.s.Close)
	return f
}

func (f *fixture) do(r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w
}

func postForm(path string, v url.Values, cookie *http.Cookie) *http.Request {
	r := httptest.NewRequest("POST", path, strings.NewReader(v.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if cookie != nil {
		r.AddCookie(cookie)
	}
	return r
}

// login opens the page and enters its code, returning the cookie.
func (f *fixture) login(t *testing.T) *http.Cookie {
	t.Helper()
	code := f.s.Open(time.Minute)
	w := f.do(postForm("/code", url.Values{"code": {code}}, nil))
	if w.Code != http.StatusSeeOther {
		t.Fatalf("code: %d", w.Code)
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == cookieName {
			if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
				t.Fatalf("cookie %+v", c)
			}
			return c
		}
	}
	t.Fatal("no cookie")
	return nil
}

func uploadReq(t *testing.T, cookie *http.Cookie, files map[string][]byte) *http.Request {
	t.Helper()
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	for name, body := range files {
		fw, err := mw.CreateFormFile("file", name)
		if err != nil {
			t.Fatal(err)
		}
		fw.Write(body)
	}
	mw.Close()
	r := httptest.NewRequest("POST", "/upload", &b)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	if cookie != nil {
		r.AddCookie(cookie)
	}
	return r
}

func msgOf(w *httptest.ResponseRecorder) string {
	u, _ := url.Parse(w.Header().Get("Location"))
	return u.Query().Get("msg")
}

func TestClosedUntilOpened(t *testing.T) {
	f := newFixture(t)
	w := f.do(httptest.NewRequest("GET", "/", nil))
	if !strings.Contains(w.Body.String(), "Uploads are closed") {
		t.Fatal("closed page not shown")
	}
	if w := f.do(postForm("/code", url.Values{"code": {"0000"}}, nil)); w.Code != http.StatusForbidden {
		t.Fatalf("code while closed: %d", w.Code)
	}
	if w := f.do(uploadReq(t, nil, map[string][]byte{"a.nes": []byte("x")})); w.Code != http.StatusForbidden {
		t.Fatalf("upload while closed: %d", w.Code)
	}
}

func TestCodeLetsInAndNewCodeLocksOut(t *testing.T) {
	f := newFixture(t)
	c := f.login(t)
	if w := f.do(withCookie(httptest.NewRequest("GET", "/", nil), c)); !strings.Contains(w.Body.String(), "No games yet") {
		t.Fatalf("list page not shown: %s", w.Body.String())
	}
	f.s.Open(time.Minute) // a new code: the old browser is out
	if w := f.do(withCookie(httptest.NewRequest("GET", "/", nil), c)); !strings.Contains(w.Body.String(), "Enter the code") {
		t.Fatal("old cookie still let in")
	}
}

func withCookie(r *http.Request, c *http.Cookie) *http.Request { r.AddCookie(c); return r }

func TestWrongCodesClose(t *testing.T) {
	f := newFixture(t)
	code := f.s.Open(time.Minute)
	wrong := "0000"
	if code == wrong {
		wrong = "1111"
	}
	for i := 0; i < maxAttempts; i++ {
		f.do(postForm("/code", url.Values{"code": {wrong}}, nil))
	}
	if _, _, ok := f.s.State(); ok {
		t.Fatal("page still open after wrong codes")
	}
	if w := f.do(postForm("/code", url.Values{"code": {code}}, nil)); w.Code != http.StatusForbidden {
		t.Fatal("the right code worked after the page closed")
	}
}

func TestExpires(t *testing.T) {
	f := newFixture(t)
	now := time.Now()
	f.s.now = func() time.Time { return now }
	c := f.login(t)
	now = now.Add(2 * time.Minute)
	if w := f.do(uploadReq(t, c, map[string][]byte{"a.nes": []byte("x")})); w.Code != http.StatusForbidden {
		t.Fatalf("upload after the time ran out: %d", w.Code)
	}
}

func zipWith(t *testing.T, names ...string) []byte {
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for _, n := range names {
		w, _ := zw.Create(n)
		w.Write([]byte("data"))
	}
	zw.Close()
	return b.Bytes()
}

func TestUploadSortsBySystem(t *testing.T) {
	f := newFixture(t)
	c := f.login(t)
	w := f.do(uploadReq(t, c, map[string][]byte{
		"Some Game.NES": []byte("nes"),
		"dir/Other.gba": []byte("gba"),
		"C64 Thing.zip": zipWith(t, "readme.txt", "thing.t64"),
	}))
	if w.Code != http.StatusSeeOther {
		t.Fatalf("upload: %d", w.Code)
	}
	for _, p := range []string{"nes/Some Game.NES", "gba/Other.gba", "c64/C64 Thing.zip"} {
		if _, err := os.Stat(filepath.Join(f.s.Dir, p)); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	list := f.do(withCookie(httptest.NewRequest("GET", "/", nil), c)).Body.String()
	for _, want := range []string{"Some Game.NES", "Commodore 64", "Game Boy Advance"} {
		if !strings.Contains(list, want) {
			t.Errorf("list lacks %s", want)
		}
	}
	assertNoTemp(t, f.s.Dir)
}

func TestUploadRefusals(t *testing.T) {
	f := newFixture(t)
	c := f.login(t)
	for name, body := range map[string][]byte{
		"notes.txt":  []byte("x"),
		"empty.zip":  zipWith(t, "readme.txt"),
		"broken.zip": []byte("not a zip"),
		"..":         []byte("x"),
	} {
		w := f.do(uploadReq(t, c, map[string][]byte{name: body}))
		if m := msgOf(w); strings.HasPrefix(m, "Added") || m == "" {
			t.Errorf("%s: kept (%q)", name, m)
		}
	}
	if games := f.s.list(); len(games) != 0 {
		t.Errorf("kept %v", games)
	}
	assertNoTemp(t, f.s.Dir)
}

func TestUploadStopsBeforeTheReserve(t *testing.T) {
	f := newFixture(t)
	c := f.login(t)
	f.free = f.s.Reserve + 10 // room for less than the file
	w := f.do(uploadReq(t, c, map[string][]byte{"big.gba": bytes.Repeat([]byte("x"), 4096)}))
	if !strings.Contains(msgOf(w), "not enough space") {
		t.Fatalf("msg %q", msgOf(w))
	}
	if games := f.s.list(); len(games) != 0 {
		t.Errorf("kept %v", games)
	}
	assertNoTemp(t, f.s.Dir)
}

func TestRemove(t *testing.T) {
	f := newFixture(t)
	c := f.login(t)
	f.do(uploadReq(t, c, map[string][]byte{"a.gb": []byte("x")}))
	outside := filepath.Join(filepath.Dir(f.s.Dir), "keep.gb")
	os.WriteFile(outside, []byte("x"), 0o600)
	for _, v := range []url.Values{
		{"system": {"gb"}, "name": {"../../keep.gb"}},
		{"system": {".."}, "name": {"keep.gb"}},
		{"system": {"gb"}, "name": {".upload-x"}},
	} {
		f.do(postForm("/delete", v, c))
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal("removed a file outside the games folder")
	}
	if w := f.do(postForm("/delete", url.Values{"system": {"gb"}, "name": {"a.gb"}}, nil)); w.Code != http.StatusForbidden {
		t.Fatal("removed without the cookie")
	}
	f.do(postForm("/delete", url.Values{"system": {"gb"}, "name": {"a.gb"}}, c))
	if len(f.s.list()) != 0 {
		t.Fatal("not removed")
	}
}

func TestCleanName(t *testing.T) {
	for in, want := range map[string]string{
		`C:\games\Homebrew.gba`:           "Homebrew.gba",
		"a/b/../.hidden.nes":              "hidden.nes",
		"tab\there.gb":                    "tabhere.gb",
		strings.Repeat("é", 200) + ".gba": strings.Repeat("é", (maxName-4)/2) + ".gba",
	} {
		got, err := cleanName(in)
		if err != nil || got != want {
			t.Errorf("cleanName(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := cleanName("..."); err == nil {
		t.Error("a name of dots was kept")
	}
}

func assertNoTemp(t *testing.T, dir string) {
	t.Helper()
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".upload-") {
			t.Errorf("left %s", e.Name())
		}
	}
}

// A big game in a zip is kept unpacked (RetroArch would unpack it into scratch memory at each play);
// a small one stays zipped.
func TestBigZipUnpacked(t *testing.T) {
	old := unpackOver
	unpackOver = 3 // "data" is 4 bytes
	t.Cleanup(func() { unpackOver = old })
	f := newFixture(t)
	c := f.login(t)
	w := f.do(uploadReq(t, c, map[string][]byte{"Big N64 Game.zip": zipWith(t, "readme.txt", "sub/Big Game.z64")}))
	if w.Code != http.StatusSeeOther {
		t.Fatalf("upload: %d", w.Code)
	}
	b, err := os.ReadFile(filepath.Join(f.s.Dir, "n64", "Big Game.z64"))
	if err != nil || string(b) != "data" {
		t.Fatalf("unpacked: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(f.s.Dir, "n64", "Big N64 Game.zip")); err == nil {
		t.Error("the zip was kept too")
	}
	assertNoTemp(t, f.s.Dir)
}

// A small N64 game in a zip is kept unpacked too: the N64 core cannot open a zip, and a second N64
// game restarts RetroArch with the game's own file. A small C64 zip stays zipped (VICE opens zips).
func TestSmallN64ZipUnpacked(t *testing.T) {
	f := newFixture(t)
	c := f.login(t)
	w := f.do(uploadReq(t, c, map[string][]byte{
		"Small N64.zip": zipWith(t, "Small.z64"),
		"Small C64.zip": zipWith(t, "Small.d64"),
	}))
	if w.Code != http.StatusSeeOther {
		t.Fatalf("upload: %d", w.Code)
	}
	if b, err := os.ReadFile(filepath.Join(f.s.Dir, "n64", "Small.z64")); err != nil || string(b) != "data" {
		t.Fatalf("N64 unpacked: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(f.s.Dir, "c64", "Small C64.zip")); err != nil {
		t.Errorf("C64 zip: %v", err)
	}
	assertNoTemp(t, f.s.Dir)
}

func TestClearTemp(t *testing.T) {
	s := &Server{Dir: t.TempDir()}
	for _, n := range []string{".upload-1", ".unpack-2", "Game.nes"} {
		os.WriteFile(filepath.Join(s.Dir, n), nil, 0o600)
	}
	s.ClearTemp()
	if m, _ := filepath.Glob(filepath.Join(s.Dir, "*")); len(m) != 1 {
		t.Fatalf("left %v", m)
	}
	assertNoTemp(t, s.Dir)
}

// A device too slow for a system refuses its files, plain or zipped, says why, and leaves it out of
// the page's list of systems; the others still go in.
func TestUploadWithout(t *testing.T) {
	f := newFixture(t)
	f.s.Without = []string{"n64"}
	c := f.login(t)
	for name, body := range map[string][]byte{
		"Space.z64": []byte("x"),
		"Space.zip": zipWith(t, "Space.n64"),
	} {
		w := f.do(uploadReq(t, c, map[string][]byte{name: body}))
		if m := msgOf(w); !strings.Contains(m, "too slow") && !strings.Contains(m, "no game file") {
			t.Errorf("%s: %q", name, m)
		}
	}
	if games := f.s.list(); len(games) != 0 {
		t.Errorf("kept %v", games)
	}
	if w := f.do(uploadReq(t, c, map[string][]byte{"Space.gba": []byte("x")})); !strings.HasPrefix(msgOf(w), "Added") {
		t.Errorf("gba: %q", msgOf(w))
	}
	if v := listPage(nil, f.s.systems(), 0, 0, time.Minute, ""); strings.Contains(v.Plays, "Nintendo 64") || !strings.Contains(v.Plays, "Game Boy Advance") {
		t.Errorf("plays %q", v.Plays)
	}
	assertNoTemp(t, f.s.Dir)
}
