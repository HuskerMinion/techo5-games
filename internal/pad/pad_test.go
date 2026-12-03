package pad

import (
	"bytes"
	"image/png"
	"math"
	"slices"
	"strings"
	"testing"
)

const W, H = 1280, 800

func at(nx, ny float64) []Button { return Hit(int(nx*W), int(ny*H), W, H) }

func TestHitZones(t *testing.T) {
	cases := []struct {
		name string
		x, y float64
		want []Button
	}{
		{"A", 0.90, 0.66, []Button{A}},
		{"B", 0.78, 0.78, []Button{B}},
		{"X", 0.90, 0.44, []Button{X}},
		{"Y", 0.78, 0.54, []Button{Y}},
		{"Start", 0.57, 0.07, []Button{Start}},
		{"Select", 0.43, 0.07, []Button{Select}},
		{"L", 0.05, 0.05, []Button{L}},
		{"R", 0.95, 0.05, []Button{R}},
		{"Menu", 0.25, 0.05, []Button{Menu}},
		{"dead center", 0.14, 0.64, nil},
		{"empty", 0.5, 0.5, nil},
		{"up", 0.14, 0.64 - 0.15, []Button{Up}},
		{"down", 0.14, 0.64 + 0.15, []Button{Down}},
		{"left", 0.14 - 0.15*0.625, 0.64, []Button{Left}},
		{"right", 0.14 + 0.15*0.625, 0.64, []Button{Right}},
		{"up-left", 0.14 - 0.11*0.625, 0.64 - 0.11, []Button{Left, Up}},
		{"down-right", 0.14 + 0.11*0.625, 0.64 + 0.11, []Button{Right, Down}},
	}
	for _, c := range cases {
		got := at(c.x, c.y)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
	if Hit(1, 1, 0, 0) != nil {
		t.Error("an empty display")
	}
}

// Each control's center is its own, on the usual landscape shapes, and the circles with their
// finger slop do not touch each other.
func TestCentersAreTheirOwn(t *testing.T) {
	for _, sz := range [][2]int{{1280, 800}, {960, 480}, {800, 480}} {
		w, h := sz[0], sz[1]
		for _, c := range Layout {
			if c.Shape == DPad {
				continue
			}
			x, y := c.X, c.Y
			if c.Shape == Rect {
				x, y = c.X+c.W/2, c.Y+c.H/2
			}
			if got := Hit(int(x*float64(w)), int(y*float64(h)), w, h); !slices.Equal(got, []Button{c.Button}) {
				t.Errorf("%dx%d %s: %v", w, h, c.Name, got)
			}
		}
		for i, c := range Layout {
			for _, d := range Layout[i+1:] {
				if c.Shape == Circle && d.Shape == Circle {
					dist := math.Hypot((c.X-d.X)*float64(w), (c.Y-d.Y)*float64(h))
					if dist <= (c.R+d.R)*float64(h)*hitSlop {
						t.Errorf("%dx%d %s and %s overlap", w, h, c.Name, d.Name)
					}
				}
			}
		}
	}
}

func TestMessage(t *testing.T) {
	m := Message(A, true)
	want := []byte{0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 8, 0, 0, 0, 1, 0, 0, 0}
	if !bytes.Equal(m, want) {
		t.Errorf("got %v", m)
	}
	if m := Message(Right, false); m[12] != 7 || m[16] != 0 || len(m) != 20 {
		t.Errorf("got %v", m)
	}
}

func TestPNG(t *testing.T) {
	b, err := PNG(640, 400)
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil || img.Bounds().Dx() != 640 || img.Bounds().Dy() != 400 {
		t.Fatalf("%v %v", err, img)
	}
	// Transparent where nothing is drawn, drawn in the A button.
	if _, _, _, a := img.At(320, 200).RGBA(); a != 0 {
		t.Error("the middle is not transparent")
	}
	if _, _, _, a := img.At(int(0.90*640), int(0.66*400)).RGBA(); a == 0 {
		t.Error("the A button was not drawn")
	}
	if _, err := PNG(10, 10); err == nil {
		t.Error("a tiny picture")
	}
}

func TestOverlayCfg(t *testing.T) {
	c := OverlayCfg("/d/overlay.png", "/d/kbd.png", 0)
	if strings.Contains(c, "overlay2_overlay") {
		t.Errorf("the hidden overlay has a picture: %q", c)
	}
	for _, w := range []string{"overlays = 3", "overlay2_full_screen = true", `overlay0_overlay = "/d/overlay.png"`, "overlay0_full_screen = true", "overlay0_descs = 0",
		`overlay1_overlay = "/d/kbd.png"`, "overlay1_full_screen = true", "overlay1_descs = 0"} {
		if !strings.Contains(c, w) {
			t.Errorf("missing %q in %q", w, c)
		}
	}
}

// first turns the ring: the empty overlay first, then the pad and the keyboard pad, so OVERLAY_NEXT
// still steps round them in the same order.
func TestOverlayCfgFirst(t *testing.T) {
	c := OverlayCfg("/d/overlay.png", "/d/kbd.png", 2)
	if strings.Contains(c, "overlay0_overlay") {
		t.Errorf("the hidden overlay has a picture: %q", c)
	}
	for _, w := range []string{`overlay1_overlay = "/d/overlay.png"`, `overlay2_overlay = "/d/kbd.png"`} {
		if !strings.Contains(c, w) {
			t.Errorf("missing %q in %q", w, c)
		}
	}
}

// On the keyboard pad only Select and Menu are buttons; the rest of the screen is the keyboard.
func TestKeyboardLayout(t *testing.T) {
	w, h := 1280, 800
	if got := HitIn(KeyboardLayout, int(0.43*float64(w)), int(0.07*float64(h)), w, h); len(got) != 1 || got[0] != Select {
		t.Errorf("select: %v", got)
	}
	if got := HitIn(KeyboardLayout, int(0.14*float64(w)), int(0.64*float64(h)), w, h); len(got) != 0 {
		t.Errorf("the D-pad's place is a button: %v", got)
	}
	if _, err := KeyboardPNG(w, h); err != nil {
		t.Fatal(err)
	}
}
