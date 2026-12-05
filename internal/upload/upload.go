// Package upload is the games' upload page on the local network: a phone or computer adds and removes
// game files. It is closed until someone taps Add games on the device, then open for a while to a
// browser that enters the code shown on the screen.
package upload

import (
	"archive/zip"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
)

// Port is the page's TCP port (the manifest's ports and page).
const Port = 32520

// System is a game system the add-on has a core for: its folder under the games folder.
type System struct {
	Dir  string
	Name string
	Exts []string
}

// Systems are the ones with a core in the runtime, in the order the page lists them.
var Systems = []System{
	{"c64", "Commodore 64", []string{".d64", ".d71", ".d81", ".g64", ".t64", ".tap", ".prg", ".p00", ".crt", ".x64"}},
	{"nes", "Nintendo (NES)", []string{".nes", ".fds", ".unf", ".unif"}},
	{"gb", "Game Boy / Color", []string{".gb", ".gbc"}},
	{"gba", "Game Boy Advance", []string{".gba"}},
	{"n64", "Nintendo 64", []string{".z64", ".n64", ".v64"}},
}

// systemFor is the system a file name's extension belongs to, of those this device plays.
func (s *Server) systemFor(name string) (System, bool) {
	ext := strings.ToLower(filepath.Ext(name))
	for _, sys := range s.systems() {
		if slices.Contains(sys.Exts, ext) {
			return sys, true
		}
	}
	return System{}, false
}

// systems are the Systems this device plays: all but Without.
func (s *Server) systems() []System {
	var out []System
	for _, sys := range Systems {
		if !slices.Contains(s.Without, sys.Dir) {
			out = append(out, sys)
		}
	}
	return out
}

const (
	maxFile     = 1 << 30 // the largest file taken
	maxName     = 180     // bytes in a file name
	maxAttempts = 5       // wrong codes before the page closes
	cookieName  = "techo5-games"
)

// Server is the upload page.
type Server struct {
	Dir     string // the games folder
	Reserve uint64 // bytes left free on Dir's file system; an upload that would go below stops
	// OnChange is told when the page opens or closes (the tile shows it).
	OnChange func()
	// Without are the systems (their Dir) this device does not play: their files are refused.
	Without []string
	// Library is the owner's network library, nil without one (library.go).
	Library Library
	libMu   sync.Mutex // the library record's reads and writes (library.go)

	mu       sync.Mutex
	code     string
	token    string
	until    time.Time
	attempts int
	timer    *time.Timer
	now      func() time.Time
	free     func(dir string) (uint64, error)
}

func (s *Server) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *Server) freeSpace() (uint64, error) {
	if s.free != nil {
		return s.free(s.Dir)
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(s.Dir, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil
}

// ClearTemp removes what an upload stopped by a crash or a power cut left in Dir: the partial upload
// and unpack files, which the page never lists.
func (s *Server) ClearTemp() {
	os.MkdirAll(s.Dir, 0o700) // and the folder is there, so the page's free space is right before the first upload
	for _, pat := range []string{".upload-*", ".unpack-*"} {
		m, _ := filepath.Glob(filepath.Join(s.Dir, pat))
		for _, f := range m {
			os.Remove(f)
		}
	}
}

// Open opens the page for d with a new code, and returns the code. A browser let in before needs the
// new code.
func (s *Server) Open(d time.Duration) string {
	n, err := rand.Int(rand.Reader, big.NewInt(10000))
	if err != nil {
		panic(err) // crypto/rand does not fail on Linux
	}
	code := fmt.Sprintf("%04d", n.Int64())
	s.mu.Lock()
	s.code, s.token, s.attempts = code, "", 0
	s.until = s.clock().Add(d)
	if s.timer != nil {
		s.timer.Stop()
	}
	s.timer = time.AfterFunc(d, s.Close)
	s.mu.Unlock()
	slog.Info("games: upload page open", "for", d)
	s.changed()
	return code
}

// Close closes the page.
func (s *Server) Close() {
	s.mu.Lock()
	was := s.code != ""
	s.code, s.token, s.until = "", "", time.Time{}
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.mu.Unlock()
	if was {
		slog.Info("games: upload page closed")
		s.changed()
	}
}

// State is the code and when the page closes; ok is false while it is closed.
func (s *Server) State() (code string, until time.Time, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.openLocked() {
		return "", time.Time{}, false
	}
	return s.code, s.until, true
}

func (s *Server) openLocked() bool { return s.code != "" && s.clock().Before(s.until) }

func (s *Server) changed() {
	if s.OnChange != nil {
		s.OnChange()
	}
}

// allowed says whether r carries the cookie of a browser let in while the page is open.
func (s *Server) allowed(r *http.Request) bool {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.openLocked() && s.token != "" && subtle.ConstantTimeCompare([]byte(c.Value), []byte(s.token)) == 1
}

// Handler serves the page.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.index)
	mux.HandleFunc("POST /code", s.enterCode)
	mux.HandleFunc("POST /upload", s.upload)
	mux.HandleFunc("POST /delete", s.remove)
	mux.HandleFunc("GET /library", s.libraryPage)
	mux.HandleFunc("POST /library/keep", s.libraryKeep)
	return headers(mux)
}

// headers keeps the page from being framed or cached, and from loading anything but itself.
func headers(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		h.ServeHTTP(w, r)
	})
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	_, until, open := s.State()
	switch {
	case !open:
		page(w, http.StatusOK, closedPage())
	case !s.allowed(r):
		page(w, http.StatusOK, codePage(""))
	default:
		free, _ := s.freeSpace()
		v := listPage(s.list(), s.systems(), free, s.Reserve, until.Sub(s.clock()), r.URL.Query().Get("msg"))
		if s.Library != nil {
			ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			v.LibState, v.LibName = s.Library.Status(ctx)
			cancel()
			v.HasLibrary = true
		}
		page(w, http.StatusOK, v)
	}
}

func (s *Server) enterCode(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	got := strings.TrimSpace(r.PostFormValue("code"))
	s.mu.Lock()
	if !s.openLocked() {
		s.mu.Unlock()
		page(w, http.StatusForbidden, closedPage())
		return
	}
	if len(got) != len(s.code) || subtle.ConstantTimeCompare([]byte(got), []byte(s.code)) != 1 {
		s.attempts++
		tooMany := s.attempts >= maxAttempts
		if tooMany {
			s.code, s.token = "", "" // closed at once: no request waiting on s.mu tries another code
		}
		s.mu.Unlock()
		if tooMany {
			slog.Warn("games: upload page closed after wrong codes")
			s.Close()
			page(w, http.StatusForbidden, closedPage())
			return
		}
		page(w, http.StatusForbidden, codePage("That code is not right. Check the one on the device's screen."))
		return
	}
	if s.token == "" {
		b := make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			s.mu.Unlock()
			http.Error(w, "no randomness", http.StatusInternalServerError)
			return
		}
		s.token = hex.EncodeToString(b)
	}
	token, until := s.token, s.until
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: token, Path: "/", Expires: until,
		HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// Game is one file in the games folder.
type Game struct {
	System System
	Name   string
	Size   int64
	// Library: put on the device from the library (a link to TECHO5's kept copy); Missing: that
	// copy has gone for now (it comes back when the library can be reached).
	Library, Missing bool
}

func (s *Server) list() []Game {
	var out []Game
	for _, sys := range Systems {
		entries, err := os.ReadDir(filepath.Join(s.Dir, sys.Dir))
		if err != nil {
			continue
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".") {
				continue
			}
			if e.Type()&os.ModeSymlink != 0 {
				g := Game{System: sys, Name: e.Name(), Library: true}
				if fi, err := os.Stat(filepath.Join(s.Dir, sys.Dir, e.Name())); err == nil {
					g.Size = fi.Size()
				} else {
					g.Missing = true
				}
				out = append(out, g)
				continue
			}
			if !e.Type().IsRegular() {
				continue
			}
			fi, err := e.Info()
			if err != nil {
				continue
			}
			out = append(out, Game{System: sys, Name: e.Name(), Size: fi.Size()})
		}
	}
	return out
}

// errNoSpace stops an upload that would leave too little room on the device.
var errNoSpace = errors.New("not enough space on the device")

func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	if !s.allowed(r) {
		page(w, http.StatusForbidden, closedPage())
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFile+1<<20)
	mr, err := r.MultipartReader()
	if err != nil {
		redirectMsg(w, r, "Choose a file first.")
		return
	}
	var added []string
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			redirectMsg(w, r, uploadedMsg(added, "The upload stopped part way."))
			return
		}
		if part.FormName() != "file" || part.FileName() == "" {
			part.Close()
			continue
		}
		name, err := s.save(part, part.FileName())
		part.Close()
		if err != nil {
			slog.Warn("games: an upload was not kept", "err", err)
			redirectMsg(w, r, uploadedMsg(added, err.Error()))
			return
		}
		added = append(added, name)
	}
	if len(added) == 0 {
		redirectMsg(w, r, "Choose a file first.")
		return
	}
	redirectMsg(w, r, uploadedMsg(added, ""))
}

func uploadedMsg(added []string, problem string) string {
	msg := ""
	if len(added) > 0 {
		msg = "Added " + strings.Join(added, ", ") + "."
	}
	if problem != "" {
		if msg != "" {
			msg += " "
		}
		msg += problem
	}
	return msg
}

// save writes one uploaded file into its system's folder and returns its name.
func (s *Server) save(r io.Reader, clientName string) (string, error) {
	name, err := cleanName(clientName)
	if err != nil {
		return "", err
	}
	isZip := strings.EqualFold(filepath.Ext(name), ".zip")
	sys, known := s.systemFor(name)
	if !known && !isZip {
		if _, other := (&Server{}).systemFor(name); other {
			return "", fmt.Errorf("%s is for a system this device is too slow for", name)
		}
		return "", fmt.Errorf("%s is not a game file this device plays", name)
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(s.Dir, ".upload-*")
	if err != nil {
		return "", err
	}
	keep := false
	defer func() {
		if !keep {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()
	if err := s.copyWithRoom(tmp, r); err != nil {
		return "", err
	}
	src := tmp.Name()
	if isZip {
		zs, zf, err := s.zipSystem(tmp)
		if err != nil {
			return "", fmt.Errorf("%s: %w", name, err)
		}
		sys = zs
		if keepUnpacked(zs, zf) {
			// RetroArch would unpack it into the add-on's memory-only scratch folder at each play:
			// a big game is kept unpacked instead.
			un, err := s.unpack(zf)
			if err != nil {
				return "", fmt.Errorf("%s: %w", name, err)
			}
			defer os.Remove(un) // gone once renamed
			if name, err = cleanName(zf.Name); err != nil {
				return "", err
			}
			src = un
		}
	}
	if src == tmp.Name() { // kept as uploaded (an unpacked game was synced by unpack)
		if err := tmp.Sync(); err != nil {
			return "", err
		}
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	dir := filepath.Join(s.Dir, sys.Dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if fi, err := os.Lstat(filepath.Join(dir, name)); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		// The upload takes the place of a game put on the device from the library.
		s.removeLibraryGame(context.Background(), sys.Dir, name)
	}
	if err := os.Rename(src, filepath.Join(dir, name)); err != nil {
		return "", err
	}
	keep = src == tmp.Name() // an unpacked game leaves its zip to be removed
	slog.Info("games: added a game", "system", sys.Dir)
	return name, nil
}

// copyWithRoom copies r to w, stopping before the file system's free space drops under Reserve or the
// file passes maxFile.
func (s *Server) copyWithRoom(w io.Writer, r io.Reader) error {
	buf := make([]byte, 1<<20)
	var total int64
	for {
		n, err := r.Read(buf)
		if n > 0 {
			total += int64(n)
			if total > maxFile {
				return fmt.Errorf("a file can be at most %d MB", maxFile>>20)
			}
			free, ferr := s.freeSpace()
			if ferr != nil {
				return ferr
			}
			if free < s.Reserve+uint64(n) {
				return errNoSpace
			}
			if _, werr := w.Write(buf[:n]); werr != nil {
				return werr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return errors.New("the upload stopped part way")
		}
	}
}

// unpackOver is the size above which a game in a zip is kept unpacked (16 MB): RetroArch unpacks a
// zipped game into the add-on's memory-only scratch folder (tmp_mb in addon.json) each time it is
// played, and a big one (N64, GBA) would not fit beside everything else there.
var unpackOver uint64 = 16 << 20

// keepUnpacked says a zipped game is kept on the device unpacked: a big one, and every N64 game.
// The N64 core cannot open a zip, so RetroArch would unpack it into the scratch folder, and a second
// N64 game restarts RetroArch (addon/reload.go) with the file its log names, which must still be
// there and carry the game's own name.
func keepUnpacked(sys System, zf *zip.File) bool {
	return zf.UncompressedSize64 > unpackOver || sys.Dir == "n64"
}

// zipSystem is the system of the first game file inside a zip, and that file.
func (s *Server) zipSystem(f *os.File) (System, *zip.File, error) {
	fi, err := f.Stat()
	if err != nil {
		return System{}, nil, err
	}
	zr, err := zip.NewReader(f, fi.Size())
	if err != nil {
		return System{}, nil, errors.New("not a zip file that can be read")
	}
	for _, zf := range zr.File {
		if sys, ok := s.systemFor(zf.Name); ok {
			return sys, zf, nil
		}
	}
	return System{}, nil, errors.New("no game file this device plays is inside")
}

// unpack writes a game out of its zip into a temporary file in Dir, keeping Reserve free, and returns
// the file's path.
func (s *Server) unpack(zf *zip.File) (string, error) {
	if zf.UncompressedSize64 > maxFile {
		return "", fmt.Errorf("a game can be at most %d MB", maxFile>>20)
	}
	r, err := zf.Open()
	if err != nil {
		return "", errors.New("the game inside could not be read")
	}
	defer r.Close()
	out, err := os.CreateTemp(s.Dir, ".unpack-*")
	if err != nil {
		return "", err
	}
	if err := s.copyWithRoom(out, r); err != nil {
		out.Close()
		os.Remove(out.Name())
		if errors.Is(err, errNoSpace) {
			return "", err
		}
		return "", errors.New("the game inside could not be read")
	}
	if err := out.Sync(); err != nil {
		out.Close()
		os.Remove(out.Name())
		return "", err
	}
	if err := out.Close(); err != nil {
		os.Remove(out.Name())
		return "", err
	}
	return out.Name(), nil
}

// cleanName makes a browser's file name safe to keep: its last element, without control characters
// or a leading dot, and not too long.
func cleanName(n string) (string, error) {
	n = n[strings.LastIndexAny(n, `/\`)+1:]
	n = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == unicode.ReplacementChar {
			return -1
		}
		return r
	}, n)
	n = strings.TrimLeft(strings.TrimSpace(n), ".")
	if n == "" {
		return "", errors.New("the file has no name")
	}
	if len(n) > maxName {
		ext := filepath.Ext(n)
		if len(ext) > 10 {
			return "", errors.New("the file's name is too long")
		}
		base := []rune(strings.TrimSuffix(n, ext))
		for len(string(base))+len(ext) > maxName {
			base = base[:len(base)-1]
		}
		n = string(base) + ext
	}
	return n, nil
}

func (s *Server) remove(w http.ResponseWriter, r *http.Request) {
	if !s.allowed(r) {
		page(w, http.StatusForbidden, closedPage())
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	sysDir, name := r.PostFormValue("system"), r.PostFormValue("name")
	ok := false
	for _, sys := range Systems {
		ok = ok || sys.Dir == sysDir
	}
	if !ok || name == "" || name != filepath.Base(name) || strings.HasPrefix(name, ".") {
		redirectMsg(w, r, "That game is not on the device.")
		return
	}
	if s.removeLibraryGame(r.Context(), sysDir, name) {
		redirectMsg(w, r, "Removed "+name+".")
		return
	}
	if err := os.Remove(filepath.Join(s.Dir, sysDir, name)); err != nil {
		redirectMsg(w, r, "That game is not on the device.")
		return
	}
	slog.Info("games: removed a game", "system", sysDir)
	redirectMsg(w, r, "Removed "+name+".")
}

func redirectMsg(w http.ResponseWriter, r *http.Request, msg string) {
	http.Redirect(w, r, "/?msg="+url.QueryEscape(msg), http.StatusSeeOther)
}

func urlQuery(s string) string { return url.QueryEscape(s) }
