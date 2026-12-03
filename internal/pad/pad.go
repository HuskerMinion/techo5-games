// Package pad is the on-screen gamepad: one layout, used both to find which button a touch is on and
// to draw the overlay picture RetroArch shows, so the two never disagree. It also builds the UDP
// messages RetroArch's network remote reads (network_remote_enable).
//
// The layout is in the visible display, landscape, as 0..1 of its width and height. Circles are
// given by their center and a radius in fractions of the height, so they stay round on any panel.
package pad

import (
	"encoding/binary"
	"math"
)

// Button is a RetroPad button: its value is RetroArch's RETRO_DEVICE_ID_JOYPAD_* id. Menu is not a
// RetroPad button: pressing it sends MENU_TOGGLE on RetroArch's stdin.
type Button int

const (
	B      Button = 0
	Y      Button = 1
	Select Button = 2
	Start  Button = 3
	Up     Button = 4
	Down   Button = 5
	Left   Button = 6
	Right  Button = 7
	A      Button = 8
	X      Button = 9
	L      Button = 10
	R      Button = 11
	Menu   Button = 100
)

// Port is the UDP port of RetroArch's network remote for player 1 (network_remote_base_port).
const Port = 55400

// Shape is how a control is drawn and hit.
type Shape int

const (
	Rect Shape = iota
	Circle
	DPad
)

// Control is one zone of the layout.
type Control struct {
	Name   string
	Shape  Shape
	Button Button // not for the D-pad, which gives Up, Down, Left and Right by angle
	// Rect: X, Y, W, H are fractions of the width and height.
	// Circle and DPad: X, Y is the center as fractions of the width and height, R the radius as a
	// fraction of the height.
	X, Y, W, H float64
	R          float64
}

// DeadZone is the part of the D-pad's radius, at its center, that presses nothing.
const DeadZone = 0.2

// Layout is the pad. Earlier entries win where zones overlap.
var Layout = []Control{
	{Name: "dpad", Shape: DPad, X: 0.14, Y: 0.64, R: 0.20},
	{Name: "A", Shape: Circle, Button: A, X: 0.90, Y: 0.66, R: 0.10},
	{Name: "B", Shape: Circle, Button: B, X: 0.78, Y: 0.78, R: 0.075},
	{Name: "X", Shape: Circle, Button: X, X: 0.90, Y: 0.44, R: 0.06},
	{Name: "Y", Shape: Circle, Button: Y, X: 0.78, Y: 0.54, R: 0.06},
	{Name: "Select", Shape: Rect, Button: Select, X: 0.38, Y: 0.03, W: 0.10, H: 0.08},
	{Name: "Start", Shape: Rect, Button: Start, X: 0.52, Y: 0.03, W: 0.10, H: 0.08},
	{Name: "L", Shape: Rect, Button: L, X: 0.02, Y: 0.02, W: 0.14, H: 0.10},
	{Name: "R", Shape: Rect, Button: R, X: 0.84, Y: 0.02, W: 0.14, H: 0.10},
	{Name: "Menu", Shape: Rect, Button: Menu, X: 0.20, Y: 0.02, W: 0.10, H: 0.08},
}

// KeyboardLayout is the pad while a computer's on-screen keyboard is up (the C64's): Select closes the
// keyboard and Menu opens RetroArch's menu; every other touch presses a key on it.
var KeyboardLayout = []Control{
	{Name: "Select", Shape: Rect, Button: Select, X: 0.38, Y: 0.03, W: 0.10, H: 0.08},
	{Name: "Menu", Shape: Rect, Button: Menu, X: 0.20, Y: 0.02, W: 0.10, H: 0.08},
}

// hitSlop widens circles a little for a finger.
const hitSlop = 1.1

// Hit returns the buttons held by a touch at (x, y) on a w x h display (visible, in pixels): none,
// one, or two for a D-pad diagonal.
func Hit(x, y, w, h int) []Button { return HitIn(Layout, x, y, w, h) }

// HitIn is Hit on another layout.
func HitIn(layout []Control, x, y, w, h int) []Button {
	if w <= 0 || h <= 0 {
		return nil
	}
	px, py := float64(x), float64(y)
	fw, fh := float64(w), float64(h)
	for _, c := range layout {
		switch c.Shape {
		case Rect:
			if px >= c.X*fw && px < (c.X+c.W)*fw && py >= c.Y*fh && py < (c.Y+c.H)*fh {
				return []Button{c.Button}
			}
		case Circle:
			if math.Hypot(px-c.X*fw, py-c.Y*fh) <= c.R*fh*hitSlop {
				return []Button{c.Button}
			}
		case DPad:
			dx, dy := px-c.X*fw, py-c.Y*fh
			d := math.Hypot(dx, dy)
			if d > c.R*fh || d < c.R*fh*DeadZone {
				continue
			}
			return directions(dx, dy)
		}
	}
	return nil
}

// directions is the D-pad buttons for an offset from its center (y grows downward): the pad is cut
// into eight 45-degree sectors, the four straight ones for one button and the four diagonals for two.
func directions(dx, dy float64) []Button {
	// Angle clockwise from "right", in sectors of 45 degrees centered on the eight directions.
	a := math.Atan2(dy, dx) * 180 / math.Pi
	if a < 0 {
		a += 360
	}
	switch int(math.Floor((a+22.5)/45)) % 8 {
	case 0:
		return []Button{Right}
	case 1:
		return []Button{Right, Down}
	case 2:
		return []Button{Down}
	case 3:
		return []Button{Down, Left}
	case 4:
		return []Button{Left}
	case 5:
		return []Button{Left, Up}
	case 6:
		return []Button{Up}
	default:
		return []Button{Up, Right}
	}
}

// Message is RetroArch's struct remote_message for a joypad button of player 1: port, device,
// index, id as int32 and state as uint16, little endian, padded to 20 bytes.
func Message(id Button, pressed bool) []byte {
	b := make([]byte, 20)
	binary.LittleEndian.PutUint32(b[0:], 0) // port
	binary.LittleEndian.PutUint32(b[4:], 1) // RETRO_DEVICE_JOYPAD
	binary.LittleEndian.PutUint32(b[8:], 0) // index
	binary.LittleEndian.PutUint32(b[12:], uint32(id))
	if pressed {
		binary.LittleEndian.PutUint16(b[16:], 1)
	}
	return b
}
