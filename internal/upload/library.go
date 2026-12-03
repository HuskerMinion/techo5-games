package upload

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Library is the owner's network library folder for the games, as TECHO5 serves it (library1): the
// page browses it, and a game put on the device is kept in TECHO5's cache and linked into its
// system's folder, where RetroArch finds it like an uploaded one.
type Library interface {
	// Status is the folder's state ("ok", "unreachable", "none", or "" while TECHO5 is not
	// connected) and the name the owner gave the library.
	Status(ctx context.Context) (state, name string)
	// List is one page of a folder (path "" is the chosen folder itself) and the cursor of the next.
	List(ctx context.Context, path, cursor string) ([]LibraryEntry, string, error)
	// Keep has the file kept in the device's cache and returns the read-only path to the kept copy.
	Keep(ctx context.Context, path string) (string, error)
	// Forget drops the file from the cache.
	Forget(ctx context.Context, path string) error
}

// LibraryEntry is one file or folder in the library.
type LibraryEntry struct {
	Name string
	Dir  bool
	Size int64
}

// libraryFile names the record of games put on the device from the library, in the games folder
// (hidden: a dot file is not a game).
const libraryFile = ".library.json"

// libraryGame is one of them: the link in a system's folder and the file in the library.
type libraryGame struct {
	System string `json:"system"`
	Name   string `json:"name"`
	Path   string `json:"path"`
}

// libraryTimeout bounds a keep: a large game over a slow share takes a while.
const libraryTimeout = 10 * time.Minute

func (s *Server) libraryGames() []libraryGame {
	var out []libraryGame
	b, err := os.ReadFile(filepath.Join(s.Dir, libraryFile))
	if err == nil {
		_ = json.Unmarshal(b, &out)
	}
	return out
}

func (s *Server) saveLibraryGames(g []libraryGame) error {
	b, err := json.MarshalIndent(g, "", " ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(s.Dir, libraryFile+".new")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(s.Dir, libraryFile))
}

// libraryView is the library page.
type libraryView struct {
	State, Name string
	Path        string   // the folder shown
	Up          string   // its parent, "" at the top
	Crumbs      []string // the folder's path, one part each
	Entries     []libraryRow
	Next        string // the next page's cursor
	Msg         string
}

type libraryRow struct {
	LibraryEntry
	Path     string // in the library
	Playable bool
	OnDevice bool
}

func (s *Server) libraryPage(w http.ResponseWriter, r *http.Request) {
	if !s.allowed(r) {
		page(w, http.StatusForbidden, closedPage())
		return
	}
	if s.Library == nil {
		redirectMsg(w, r, "This version has no library.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	q := r.URL.Query()
	dir := q.Get("path")
	v := libraryView{Path: dir, Msg: q.Get("msg")}
	v.State, v.Name = s.Library.Status(ctx)
	if dir != "" {
		v.Crumbs = strings.Split(dir, "/")
		if up := path.Dir(dir); up != "." {
			v.Up = up
		}
	}
	if v.State == "ok" {
		entries, next, err := s.Library.List(ctx, dir, q.Get("cursor"))
		if err != nil {
			v.Msg = "The library could not be read: " + err.Error()
		}
		on := map[string]bool{}
		for _, g := range s.libraryGames() {
			on[g.Path] = true
		}
		for _, e := range entries {
			p := e.Name
			if dir != "" {
				p = dir + "/" + e.Name
			}
			_, known := s.systemFor(e.Name)
			playable := !e.Dir && (known || strings.EqualFold(filepath.Ext(e.Name), ".zip"))
			if !e.Dir && !playable {
				continue
			}
			v.Entries = append(v.Entries, libraryRow{LibraryEntry: e, Path: p, Playable: playable, OnDevice: on[p]})
		}
		v.Next = next
	}
	libraryTmplPage(w, http.StatusOK, v)
}

// libraryKeep puts one game from the library on the device.
func (s *Server) libraryKeep(w http.ResponseWriter, r *http.Request) {
	if !s.allowed(r) {
		page(w, http.StatusForbidden, closedPage())
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	p := r.PostFormValue("path")
	back := func(msg string) {
		dir := path.Dir(p)
		if dir == "." {
			dir = ""
		}
		http.Redirect(w, r, "/library?path="+urlQuery(dir)+"&msg="+urlQuery(msg), http.StatusSeeOther)
	}
	if s.Library == nil || p == "" {
		back("That game is not in the library.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), libraryTimeout)
	defer cancel()
	name, err := s.putOnDevice(ctx, p)
	if err != nil {
		slog.Warn("games: a library game was not put on the device", "err", err)
		back(err.Error())
		return
	}
	back("Put " + name + " on the device.")
}

// putOnDevice keeps the library's file p and links it into its system's folder.
func (s *Server) putOnDevice(ctx context.Context, p string) (string, error) {
	name := path.Base(p)
	for _, g := range s.libraryGames() {
		if g.Path == p {
			return "", errors.New(name + " is on the device already.")
		}
	}
	sys, known := s.systemFor(name)
	isZip := strings.EqualFold(filepath.Ext(name), ".zip")
	if !known && !isZip {
		if _, other := (&Server{}).systemFor(name); other {
			return "", errors.New(name + " is for a system this device is too slow for.")
		}
		return "", errors.New(name + " is not a game file this device plays.")
	}
	kept, err := s.Library.Keep(ctx, p)
	if err != nil {
		return "", errors.New("The library could not give " + name + ": " + err.Error())
	}
	if isZip {
		f, err := os.Open(kept)
		if err != nil {
			return "", err
		}
		zs, _, err := s.zipSystem(f)
		f.Close()
		if err != nil {
			return "", errors.New(name + ": " + err.Error())
		}
		sys = zs
	}
	dir := filepath.Join(s.Dir, sys.Dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	link := name
	if _, err := os.Lstat(filepath.Join(dir, link)); err == nil {
		ext := filepath.Ext(name)
		link = strings.TrimSuffix(name, ext) + " (library)" + ext
		if _, err := os.Lstat(filepath.Join(dir, link)); err == nil {
			return "", errors.New("A game named " + name + " is on the device already.")
		}
	}
	if err := os.Symlink(kept, filepath.Join(dir, link)); err != nil {
		return "", err
	}
	games := append(s.libraryGames(), libraryGame{System: sys.Dir, Name: link, Path: p})
	if err := s.saveLibraryGames(games); err != nil {
		os.Remove(filepath.Join(dir, link))
		return "", err
	}
	slog.Info("games: put a library game on the device", "system", sys.Dir)
	if s.OnChange != nil {
		s.OnChange()
	}
	return name, nil
}

// removeLibraryGame takes a library game off the device: its link goes and the cache may drop it.
// It says false when the game is not one from the library.
func (s *Server) removeLibraryGame(ctx context.Context, sysDir, name string) bool {
	games := s.libraryGames()
	i := slices.IndexFunc(games, func(g libraryGame) bool { return g.System == sysDir && g.Name == name })
	if i < 0 {
		return false
	}
	g := games[i]
	os.Remove(filepath.Join(s.Dir, sysDir, name))
	if err := s.saveLibraryGames(slices.Delete(games, i, i+1)); err != nil {
		slog.Warn("games: library record not saved", "err", err)
	}
	if s.Library != nil {
		if err := s.Library.Forget(ctx, g.Path); err != nil {
			slog.Info("games: the library cache kept a removed game", "err", err)
		}
	}
	return true
}

// RestoreLibrary keeps again each library game whose kept copy has gone (the cache made room, or the
// owner freed up space), so its link works again; one whose file left the library is left as it is.
func (s *Server) RestoreLibrary(ctx context.Context) {
	if s.Library == nil {
		return
	}
	if state, _ := s.Library.Status(ctx); state != "ok" {
		return
	}
	games := s.libraryGames()
	changed := false
	for i, g := range games {
		link := filepath.Join(s.Dir, g.System, g.Name)
		if _, err := os.Stat(link); err == nil {
			continue // the link leads to its kept copy
		}
		kept, err := s.Library.Keep(ctx, g.Path)
		if err != nil {
			slog.Info("games: a library game could not be kept again", "err", err)
			continue
		}
		if old, err := os.Readlink(link); err == nil && old == kept {
			continue
		}
		os.Remove(link)
		if err := os.Symlink(kept, link); err != nil {
			slog.Warn("games: library link not made", "err", err)
			continue
		}
		games[i] = g
		changed = true
	}
	if changed {
		if err := s.saveLibraryGames(games); err != nil {
			slog.Warn("games: library record not saved", "err", err)
		}
	}
}
