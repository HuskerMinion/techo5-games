package main

import (
	"context"
	"errors"

	"github.com/HuskerMinion/techo5-games/internal/addon"
	"github.com/HuskerMinion/techo5-games/internal/upload"
	"github.com/HuskerMinion/techo5/echod/pkg/addonapi"
)

// libraryUse is the games' library folder, as addon.json declares it.
const libraryUse = "games"

// library is the upload page's Library over TECHO5's add-on API (library1).
type library struct{ svc *addon.Service }

var errNotConnected = errors.New("TECHO5 is not connected")

func (l library) api() (*addonapi.Client, error) {
	if c := l.svc.API(); c != nil {
		return c, nil
	}
	return nil, errNotConnected
}

func (l library) Status(ctx context.Context) (string, string) {
	c, err := l.api()
	if err != nil {
		return "", ""
	}
	uses, err := c.LibraryStatus(ctx)
	if err != nil {
		return "", ""
	}
	for _, u := range uses {
		if u.Use == libraryUse {
			return u.State, u.Name
		}
	}
	return "", ""
}

func (l library) List(ctx context.Context, path, cursor string) ([]upload.LibraryEntry, string, error) {
	c, err := l.api()
	if err != nil {
		return nil, "", err
	}
	page, err := c.LibraryList(ctx, libraryUse, path, cursor)
	if err != nil {
		return nil, "", err
	}
	out := make([]upload.LibraryEntry, 0, len(page.Entries))
	for _, e := range page.Entries {
		out = append(out, upload.LibraryEntry{Name: e.Name, Dir: e.Dir, Size: e.Size})
	}
	return out, page.Cursor, nil
}

func (l library) Keep(ctx context.Context, path string) (string, error) {
	c, err := l.api()
	if err != nil {
		return "", err
	}
	h, err := c.LibraryOpen(ctx, libraryUse, path, true)
	if err != nil {
		return "", err
	}
	// The kept copy stays when the handle closes: it leaves only when the cache makes room.
	_ = c.LibraryClose(ctx, h.Handle)
	if h.Path == "" {
		// TECHO5 read it from the share without keeping it: today's limit for keeping files is used
		// up, or the file does not fit in the cache or in the device's free space.
		return "", errors.New("the device can't keep a copy of it right now. Today's limit for keeping library files may be used up (try again tomorrow, or raise it in the device's setup page under System > Libraries > Storage), or there's no room for it")
	}
	return h.Path, nil
}

func (l library) Forget(ctx context.Context, path string) error {
	c, err := l.api()
	if err != nil {
		return err
	}
	return c.LibraryForget(ctx, libraryUse, path)
}
