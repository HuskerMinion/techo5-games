package upload

import (
	"fmt"
	"html/template"
	"net/http"
	"strings"
	"time"
)

var funcs = template.FuncMap{
	"mb": func(n any) string {
		var v float64
		switch x := n.(type) {
		case int64:
			v = float64(x)
		case uint64:
			v = float64(x)
		}
		if v >= 1<<30 {
			return fmt.Sprintf("%.1f GB", v/(1<<30))
		}
		if v < 1<<20 {
			return fmt.Sprintf("%.0f KB", max(1, v/(1<<10))) // C64 games are a few KB
		}
		return fmt.Sprintf("%.1f MB", v/(1<<20))
	},
}

// head is every page's start: its styles and its opening tags.
const head = `<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>TECHO5 Games</title>
<style>
:root{color-scheme:light dark;--fg:#1d1d1f;--muted:#6e6e73;--bg:#fafafa;--card:#fff;--line:#d2d2d7;--accent:#0a66c2}
@media (prefers-color-scheme:dark){:root{--fg:#f5f5f7;--muted:#a1a1a6;--bg:#111;--card:#1c1c1e;--line:#3a3a3c;--accent:#4c9aff}}
body{margin:0;background:var(--bg);color:var(--fg);font:16px/1.45 system-ui,sans-serif}
main{max-width:640px;margin:0 auto;padding:16px}
h1{font-size:1.4em;margin:.4em 0}
h2{font-size:1.05em;margin:1.4em 0 .4em}
.card{background:var(--card);border:1px solid var(--line);border-radius:12px;padding:14px 16px;margin:12px 0}
.muted{color:var(--muted);font-size:.92em}
.msg{border-left:4px solid var(--accent)}
input[type=text]{font-size:1.6em;letter-spacing:.3em;width:6em;padding:6px 8px;border:1px solid var(--line);border-radius:8px;background:var(--bg);color:var(--fg)}
button{font:inherit;padding:8px 16px;border-radius:8px;border:0;background:var(--accent);color:#fff;cursor:pointer}
button.link{background:none;color:var(--accent);padding:0 4px}
ul{list-style:none;padding:0;margin:0}
li{display:flex;justify-content:space-between;align-items:center;gap:8px;padding:6px 0;border-top:1px solid var(--line)}
li:first-child{border-top:0}
li span{overflow-wrap:anywhere}
form.inline{display:inline;margin:0}
</style></head><body><main>
`

var tmpl = template.Must(template.New("page").Funcs(funcs).Parse(head + `<h1>Games on this device</h1>
{{if eq .Kind "closed"}}
<div class="card"><p>Uploads are closed.</p>
<p class="muted">On the device, open <b>Add-ons</b>, then <b>Games</b>, and tap <b>Add games</b>. Then reload this page.</p></div>
{{else if eq .Kind "code"}}
{{if .Msg}}<div class="card msg">{{.Msg}}</div>{{end}}
<div class="card"><form method="post" action="/code">
<p>Enter the code shown on the device's screen.</p>
<p><input type="text" name="code" inputmode="numeric" autocomplete="off" maxlength="4" autofocus> <button>Continue</button></p>
</form></div>
{{else}}
{{if .Msg}}<div class="card msg">{{.Msg}}</div>{{end}}
<div class="card"><form method="post" action="/upload" enctype="multipart/form-data">
<p><input type="file" name="file" multiple></p>
<p><button>Upload</button></p>
<p class="muted">{{.Plays}} files, or a .zip with one inside. Up to 1 GB each. {{mb .Free}} free; uploads stop with {{mb .Reserve}} left. Open for {{.Left}} more.</p>
</form></div>
{{if .HasLibrary}}<h2>Your library</h2>
<div class="card">{{if eq .LibState "ok"}}<p><a href="/library">Browse {{.LibName}}</a> and put games on the device.</p>
<p class="muted">They are kept on the device, so they play even when the library can't be reached.</p>
{{else if eq .LibState "unreachable"}}<p>{{.LibName}} can't be reached from the device right now.</p><p class="muted">Games already put on the device still play.</p>
{{else if eq .LibState "none"}}<p class="muted">To play games from a network share: on the device's setup page, open <b>Add-ons</b>, then <b>Games</b>, and choose a library folder.</p>
{{else}}<p class="muted">The library is not available right now.</p>{{end}}</div>
{{end}}
<h2>On the device</h2>
<div class="card">{{if .Games}}<ul>
{{range .Games}}<li><span>{{.Name}} <span class="muted">· {{.System.Name}}{{if .Missing}} · from the library, back when it can be reached{{else}} · {{mb .Size}}{{if .Library}} · from the library{{end}}{{end}}</span></span>
<form class="inline" method="post" action="/delete"><input type="hidden" name="system" value="{{.System.Dir}}"><input type="hidden" name="name" value="{{.Name}}"><button class="link">Remove</button></form></li>
{{end}}</ul>{{else}}<p class="muted">No games yet.</p>{{end}}</div>
{{end}}
` + "</main></body></html>"))

var libraryTmpl = template.Must(template.New("library").Funcs(funcs).Parse(head + `<h1>Your library{{if .Name}}: {{.Name}}{{end}}</h1>
<p><a href="/">Back to games on this device</a></p>
{{if .Msg}}<div class="card msg">{{.Msg}}</div>{{end}}
{{if eq .State "ok"}}
<p class="muted"><a href="/library">Top</a>{{range .Crumbs}} / {{.}}{{end}}</p>
<div class="card">{{if .Entries}}<ul>
{{if .Path}}<li><span><a href="/library?path={{.Up}}">Up one folder</a></span></li>{{end}}
{{range .Entries}}<li>{{if .Dir}}<span><a href="/library?path={{.Path}}">{{.Name}}/</a></span>
{{else}}<span>{{.Name}} <span class="muted">· {{mb .Size}}</span></span>
{{if .OnDevice}}<span class="muted">On the device</span>{{else}}<form class="inline" method="post" action="/library/keep"><input type="hidden" name="path" value="{{.Path}}"><button class="link">Put on device</button></form>{{end}}{{end}}</li>
{{end}}</ul>{{else}}<p class="muted">No games or folders here.</p>{{end}}</div>
{{if .Next}}<p><a href="/library?path={{.Path}}&amp;cursor={{.Next}}">More</a></p>{{end}}
<p class="muted">A game put on the device is kept there, so it plays even when the library can't be reached. It appears in RetroArch in its system's folder.</p>
{{else if eq .State "unreachable"}}<div class="card"><p>{{.Name}} can't be reached from the device right now.</p></div>
{{else}}<div class="card"><p class="muted">No library folder is chosen for Games. On the device's setup page, open <b>Add-ons</b>, then <b>Games</b>, and choose one.</p></div>{{end}}
` + "</main></body></html>"))

type view struct {
	Kind    string
	Msg     string
	Games   []Game
	Free    uint64
	Reserve uint64
	Left    string
	Plays   string // the systems this device plays, for the upload card
	// The library's card: shown when the device has library1; its state and name (library.go).
	HasLibrary        bool
	LibState, LibName string
}

func closedPage() view         { return view{Kind: "closed"} }
func codePage(msg string) view { return view{Kind: "code", Msg: msg} }
func listPage(g []Game, systems []System, free, reserve uint64, left time.Duration, msg string) view {
	mins := int(left.Round(time.Minute) / time.Minute)
	l := fmt.Sprintf("%d minutes", mins)
	if mins <= 1 {
		l = "about a minute"
	}
	if len(msg) > 400 {
		msg = msg[:strings.LastIndex(msg[:400], " ")+1] + "…"
	}
	short := map[string]string{"nes": "NES", "gb": "Game Boy"}
	var names []string
	for _, sys := range systems {
		if n, ok := short[sys.Dir]; ok {
			names = append(names, n)
		} else {
			names = append(names, sys.Name)
		}
	}
	plays := strings.Join(names, ", ")
	if len(names) > 1 {
		plays = strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
	}
	return view{Kind: "list", Games: g, Free: free, Reserve: reserve, Left: l, Msg: msg, Plays: plays}
}

func page(w http.ResponseWriter, status int, v view) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = tmpl.Execute(w, v)
}

func libraryTmplPage(w http.ResponseWriter, status int, v libraryView) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = libraryTmpl.Execute(w, v)
}
