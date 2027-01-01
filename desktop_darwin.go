//go:build darwin && cgo

package anewhand

/*
#cgo CFLAGS: -fblocks -fobjc-arc
#cgo LDFLAGS: -framework AppKit -framework ApplicationServices -framework ImageIO -framework ScreenCaptureKit
#include "desktop_darwin.h"
*/
import "C"

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf16"
	"unsafe"
)

// DesktopStatus checks existing macOS access without prompting or capturing.
func DesktopStatus() Permissions {
	if !C.ah_supported() {
		return Permissions{}
	}
	name := C.ah_frontmost()
	defer C.free(unsafe.Pointer(name))
	return Permissions{
		Supported: true, ScreenRecording: bool(C.ah_has_screen()),
		Accessibility: bool(C.ah_has_access()), Frontmost: C.GoString(name),
	}
}

type desktopDriver struct {
	bundle string
	window C.AHWindow
	last   []Element
	Held
	x, y      int
	realtime  bool
	clipboard string
}

// FocusedTextAreaEmpty checks whether the selected application's focused
// window has an empty AXTextArea focused, without reading document contents.
// It returns false if the app does not expose the necessary attributes.
func FocusedTextAreaEmpty(bundleID string) bool {
	if bundleID == "" || strings.ContainsRune(bundleID, 0) || !bool(C.ah_supported()) {
		return false
	}
	name := C.CString(bundleID)
	defer C.free(unsafe.Pointer(name))
	return bool(C.ah_empty_text_area(name))
}

// Avoid interleaving drag, input and capture from multiple desktop sessions.
var desktopBusy = make(chan struct{}, 1)

// Protected by desktopBusy. A held input cannot be inherited by a second
// session between its down and up events.
var desktopOwner *desktopDriver

func openDesktop(bundleID string) (Driver, error) {
	if bundleID == "" || strings.ContainsRune(bundleID, 0) {
		return nil, ErrAuthorization
	}
	if !C.ah_supported() {
		return nil, ErrUnsupported
	}
	w, err := focusedWindow(bundleID)
	if err != nil {
		return nil, err
	}
	return &desktopDriver{bundle: bundleID, window: w}, nil
}

func focusedWindow(bundle string) (C.AHWindow, error) {
	var w C.AHWindow
	if !C.ah_has_screen() || !C.ah_has_access() {
		return w, errors.New("computer_use: grant Screen & System Audio Recording and Accessibility to the host in macOS Privacy & Security")
	}
	name := C.CString(bundle)
	defer C.free(unsafe.Pointer(name))
	if !C.ah_focused(name, &w) {
		return w, errors.New("computer_use: focus a normal window of the selected app on the main display")
	}
	return w, nil
}

func (d *desktopDriver) AnewHandTarget() (int, int, string) {
	return int(d.window.pid), -1, ""
}

func indicateWindow(pid, index int, title string) func() {
	t := C.CString(title)
	defer C.free(unsafe.Pointer(t))
	token := C.ah_indicator(C.int(pid), C.int(index), t)
	return func() { C.ah_indicator_end(token) }
}

func (d *desktopDriver) Size() (int, int)    { return int(d.window.width), int(d.window.height) }
func (d *desktopDriver) Close() error        { d.clipboard = ""; return nil }
func (d *desktopDriver) setRealtime(on bool) { d.realtime = on }

func (d *desktopDriver) verify(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	w, err := focusedWindow(d.bundle)
	if err != nil {
		return err
	}
	if w != d.window {
		return errors.New("computer_use: target window or display changed; open a new session")
	}
	return ctx.Err()
}

func (d *desktopDriver) controls() []Element {
	raw := C.ah_controls(d.window)
	if raw == nil {
		return nil
	}
	defer C.free(unsafe.Pointer(raw))
	var els []Element
	if json.Unmarshal([]byte(C.GoString(raw)), &els) != nil {
		return nil
	}
	return els
}

func (d *desktopDriver) Perform(ctx context.Context, a Action) (result Frame, err error) {
	select {
	case <-ctx.Done():
		return Frame{}, ctx.Err()
	case desktopBusy <- struct{}{}:
		defer func() { <-desktopBusy }()
	}
	if desktopOwner != nil && desktopOwner != d {
		return Frame{}, errors.New("computer_use: another session holds desktop input")
	}
	defer func() {
		if d.Held.Empty() {
			desktopOwner = nil
		} else {
			desktopOwner = d
		}
	}()
	if err := d.verify(ctx); err != nil {
		return Frame{}, err
	}
	if a.Action == "hotkey" && (a.Key == "Control+v" || a.Key == "Meta+v") {
		if d.clipboard == "" {
			return Frame{}, errors.New("computer_use: session clipboard empty")
		}
		a = Action{Action: "type", Text: d.clipboard}
	}
	if a.Ref > 0 || a.Action == "type" || a.Action == "key" || a.Action == "hotkey" || a.Action == "key_down" {
		current := d.controls()
		if a.Ref > 0 && !SameControl(d.last, current, a.Ref) {
			return Frame{}, ErrStale
		}
		if a.Ref == 0 && !SameFocus(d.last, current, a.Action == "type") {
			return Frame{}, ErrStale
		}
		if a.Action == "type" && !C.ah_text_focus(d.window) {
			return Frame{}, errors.New("computer_use: focus a non-secure text field in the target window")
		}
		if err := d.verify(ctx); err != nil {
			return Frame{}, err
		}
	}
	if a.Action != "screenshot" {
		// Once dispatch begins, a transport error or a failed observation
		// cannot prove that input was not delivered. Stop automatic replay.
		defer func() {
			if err != nil {
				err = errors.Join(ErrUncertain, err)
			}
		}()
		if err := d.input(ctx, a); err != nil {
			return Frame{}, err
		}
		// Allow the target's event loop to process input before the next observation.
		settle := 120 * time.Millisecond
		if d.realtime {
			settle = 16 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return Frame{}, ctx.Err()
		case <-time.After(settle):
		}
		if err := d.verify(ctx); err != nil {
			return Frame{}, err
		}
	}
	d.last = d.controls()
	if err := d.verify(ctx); err != nil {
		return Frame{}, err
	}
	var n C.int
	jpeg := C.ah_screenshot(d.window, &n)
	if jpeg == nil {
		return Frame{}, errors.New("computer_use: window capture failed; verify Screen Recording access and window visibility")
	}
	defer C.free(jpeg)
	if err := d.verify(ctx); err != nil {
		return Frame{}, err
	}
	result = Frame{Elements: d.last, JPEG: C.GoBytes(jpeg, n), Text: fmt.Sprintf("Window %dx%d. Coordinates are relative to its top left.", d.window.width, d.window.height)}
	if a.Action == "copy" {
		result.Feedback = "Text stored in session clipboard"
	}
	return result, nil
}

var errEvent = errors.New("computer_use: could not create input event")
var errCovered = errors.New("computer_use: input point is outside or obscured by another window")

// Virtual key codes from macOS Events.h. Control+a represents Select All,
// which uses Command on macOS. Arbitrary shortcuts are not accepted.
var desktopKeys = map[string]uint16{
	"Enter": 36, "Tab": 48, "Shift+Tab": 48, "Backspace": 51,
	"Escape": 53, "Space": 49, "Delete": 117, "Home": 115, "End": 119,
	"ArrowUp": 126, "ArrowDown": 125, "ArrowLeft": 123, "ArrowRight": 124,
	"Control+a": 0,
}

func (d *desktopDriver) input(ctx context.Context, a Action) error {
	w := d.window
	switch a.Action {
	case "key":
		if len(d.Keys) > 0 {
			return d.press(a.Key)
		}
		code, ok := desktopKeys[a.Key]
		if !ok || !bool(C.ah_key(w, C.uint16_t(code), C.bool(a.Key == "Shift+Tab"), C.bool(a.Key == "Control+a"), nil, 0)) {
			return errEvent
		}
	case "type":
		return typeUnicode(a.Text, func(part []uint16) error {
			if err := d.verify(ctx); err != nil {
				return err
			}
			if !C.ah_text_focus(w) || !C.ah_key(w, 0, false, false, (*C.uint16_t)(&part[0]), C.int(len(part))) {
				return errEvent
			}
			return nil
		})
	case "scroll":
		if a.At || len(d.Keys) > 0 {
			return d.wheel(a)
		}
		if !C.ah_visible(w, w.width/2, w.height/2) {
			return errCovered
		}
		if !C.ah_scroll(w, C.int(a.DeltaX), C.int(a.DeltaY)) {
			return errEvent
		}
	case "click", "double_click", "move", "drag":
		if !d.Held.Empty() || a.DurationMS != 0 || a.Button != "" && a.Button != "left" {
			return d.gesture(ctx, a)
		}
		return d.pointer(ctx, a)
	case "mouse_down", "mouse_up", "right_click", "middle_click", "triple_click", "long_press", "swipe":
		return d.gesture(ctx, a)
	case "key_down", "key_up":
		if err := d.keyEvent(a.Key, a.Action == "key_down", 0); err != nil {
			return err
		}
		return d.Held.Update(a)
	case "hotkey":
		return d.press(a.Key)
	case "navigate_back":
		return d.press("Meta+[")
	case "navigate_home":
		return d.press("Home")
	case "copy":
		d.clipboard = a.Text
	default:
		return errors.New("computer_use: unsupported action")
	}
	return nil
}

// Use bounded UTF-16 chunks without splitting supplementary characters or
// replacing clipboard contents. The native call consumes each chunk in place.
func typeUnicode(text string, send func([]uint16) error) error {
	units := utf16.Encode([]rune(text))
	for len(units) > 0 {
		end := min(16, len(units))
		if utf16.IsSurrogate(rune(units[end-1])) && units[end-1] <= 0xdbff {
			end--
		}
		if err := send(units[:end]); err != nil {
			return err
		}
		units = units[end:]
	}
	return nil
}

func (d *desktopDriver) pointer(ctx context.Context, a Action) error {
	w := d.window
	x, y := C.int(a.X), C.int(a.Y)
	if !C.ah_visible(w, x, y) {
		return errCovered
	}
	if a.Action == "click" && a.Ref > 0 && a.Ref <= len(d.last) {
		el := d.last[a.Ref-1]
		if el.Role == "AXButton" && el.Name != "" && !strings.ContainsRune(el.Name, 0) {
			label := C.CString(el.Name)
			defer C.free(unsafe.Pointer(label))
			switch C.ah_press(w, x, y, label) {
			case 1:
				return nil
			case -1:
				return ErrUncertain
			}
			if err := d.verify(ctx); err != nil {
				return err
			}
			if !C.ah_visible(w, x, y) {
				return errCovered
			}
		}
	}
	if a.Action == "move" {
		if !C.ah_mouse(w, C.AH_MOVE, x, y, 0) {
			return errEvent
		}
		return nil
	}
	if a.Action == "drag" {
		if !C.ah_visible(w, C.int(a.ToX), C.int(a.ToY)) {
			return errCovered
		}
		if !C.ah_mouse(w, C.AH_DOWN, x, y, 1) {
			return errEvent
		}
		// Release at the last verified point even on cancellation.
		defer func() { C.ah_mouse(w, C.AH_UP, x, y, 1) }()
		for i := 1; i <= 12; i++ {
			if err := d.verify(ctx); err != nil {
				return err
			}
			nx, ny := C.int(a.X+(a.ToX-a.X)*i/12), C.int(a.Y+(a.ToY-a.Y)*i/12)
			if !C.ah_visible(w, nx, ny) {
				return errCovered
			}
			if !C.ah_mouse(w, C.AH_DRAG, nx, ny, 1) {
				return errEvent
			}
			x, y = nx, ny
		}
		return nil
	}
	if !C.ah_mouse(w, C.AH_DOWN, x, y, 1) || !C.ah_mouse(w, C.AH_UP, x, y, 1) {
		return errEvent
	}
	if a.Action == "double_click" {
		if err := d.verify(ctx); err != nil {
			return err
		}
		if !C.ah_visible(w, x, y) {
			return errCovered
		}
		if !C.ah_mouse(w, C.AH_DOWN, x, y, 2) || !C.ah_mouse(w, C.AH_UP, x, y, 2) {
			return errEvent
		}
	}
	return nil
}
