//go:build darwin && cgo

package anewhand

/*
#include <ApplicationServices/ApplicationServices.h>
#include "desktop_darwin.h"
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

func (d *desktopDriver) ExtraActions() []string {
	return []string{"triple_click", "middle_click", "right_click", "long_press", "swipe", "mouse_down", "mouse_up", "key_down", "key_up", "hotkey", "navigate_back", "navigate_home", "copy"}
}

// ANSI virtual key positions from Events.h. Arbitrary text still goes through
// the existing Unicode path, independent of the user's keyboard layout.
var virtualKeys = map[string]uint16{
	"a": 0, "s": 1, "d": 2, "f": 3, "h": 4, "g": 5, "z": 6, "x": 7, "c": 8, "v": 9, "b": 11,
	"q": 12, "w": 13, "e": 14, "r": 15, "y": 16, "t": 17, "1": 18, "2": 19, "3": 20, "4": 21, "6": 22, "5": 23, "=": 24, "9": 25, "7": 26, "-": 27, "8": 28, "0": 29, "]": 30, "o": 31, "u": 32, "[": 33, "i": 34, "p": 35,
	"Enter": 36, "l": 37, "j": 38, "'": 39, "k": 40, ";": 41, "\\": 42, ",": 43, "/": 44, "n": 45, "m": 46, ".": 47, "Tab": 48, "Space": 49, "\x60": 50, "Backspace": 51, "Escape": 53, "Meta": 55, "Shift": 56, "Alt": 58, "Control": 59,
	"F1": 122, "F2": 120, "F3": 99, "F4": 118, "F5": 96, "F6": 97, "F7": 98, "F8": 100, "F9": 101, "F10": 109, "F11": 103, "F12": 111,
	"Home": 115, "End": 119, "Insert": 114, "PageUp": 116, "PageDown": 121, "Delete": 117, "ArrowLeft": 123, "ArrowRight": 124, "ArrowDown": 125, "ArrowUp": 126,
	"MetaRight": 54, "ShiftRight": 60, "AltRight": 61, "ControlRight": 62, "CapsLock": 57, "AltGraph": 61,
	"Numpad0": 82, "Numpad1": 83, "Numpad2": 84, "Numpad3": 85, "Numpad4": 86, "Numpad5": 87, "Numpad6": 88, "Numpad7": 89, "Numpad8": 91, "Numpad9": 92,
	"NumpadDecimal": 65, "NumpadMultiply": 67, "NumpadAdd": 69, "NumLock": 71, "NumpadDivide": 75, "NumpadEnter": 76, "NumpadSubtract": 78,
}

func virtualKey(key string) (uint16, bool, error) {
	const shifted = "~!@#$%^&*()_+{}|:\"<>?"
	const plain = "\x601234567890-=[]\\;',./"
	shift := false
	if i := strings.Index(shifted, key); len(key) == 1 && i >= 0 {
		key = plain[i : i+1]
		shift = true
	}
	code, ok := virtualKeys[key]
	if !ok {
		return 0, false, fmt.Errorf("computer_use: unmapped macOS key %q", key)
	}
	return code, shift, nil
}

func (d *desktopDriver) CheckAction(a Action) error {
	switch a.Action {
	case "key_down", "key_up", "hotkey":
		keys, err := ParseChord(a.Key)
		if err != nil {
			return err
		}
		for _, k := range keys {
			if _, _, err := virtualKey(k); err != nil {
				return err
			}
		}
	}
	return nil
}
func desktopModifiers(keys []string) C.CGEventFlags {
	var flags C.CGEventFlags
	for _, k := range keys {
		switch Modifier(k) {
		case "Shift":
			flags |= C.kCGEventFlagMaskShift
		case "Control":
			flags |= C.kCGEventFlagMaskControl
		case "Meta":
			flags |= C.kCGEventFlagMaskCommand
		case "Alt":
			flags |= C.kCGEventFlagMaskAlternate
		}
	}
	return flags
}

// System-wide posting and the system clipboard are never used by this driver.
func (d *desktopDriver) post(e C.CGEventRef, flags C.CGEventFlags) error {
	if e == 0 {
		return errEvent
	}
	defer C.CFRelease(C.CFTypeRef(e))
	if d.window.pid <= 0 {
		return ErrAuthorization
	}
	C.CGEventSetFlags(e, flags)
	C.CGEventPostToPid(C.pid_t(d.window.pid), e)
	return nil
}

func (d *desktopDriver) keyEvent(k string, down bool, extra C.CGEventFlags) error {
	code, shift, err := virtualKey(k)
	if err != nil {
		return err
	}
	flags := desktopModifiers(d.Keys) | extra
	mask := desktopModifiers([]string{k})
	if down {
		flags |= mask
	} else {
		if !slices.ContainsFunc(d.Keys, func(held string) bool { return held != k && Modifier(held) == Modifier(k) }) {
			flags &^= mask
		}
	}
	if shift {
		flags |= C.kCGEventFlagMaskShift
	}
	return d.post(C.CGEventCreateKeyboardEvent(0, C.CGKeyCode(code), C.bool(down)), flags)
}

func (d *desktopDriver) press(chord string) error {
	if chord == "Control+a" {
		chord = "Meta+a"
	}
	keys, err := ParseChord(chord)
	if err != nil {
		return err
	}
	f := desktopModifiers(keys[:len(keys)-1])
	k := keys[len(keys)-1]
	if err := d.keyEvent(k, true, f); err != nil {
		return err
	}
	return d.keyEvent(k, false, f)
}

func (d *desktopDriver) point(x, y int) C.CGPoint {
	return C.CGPointMake(C.CGFloat(d.window.x)+C.CGFloat(x), C.CGFloat(d.window.y)+C.CGFloat(y))
}

func (d *desktopDriver) wheel(a Action) error {
	x, y := a.X, a.Y
	if !a.At {
		x, y = int(d.window.width)/2, int(d.window.height)/2
	}
	if !C.ah_visible(d.window, C.int(x), C.int(y)) {
		return errCovered
	}
	e := C.CGEventCreateScrollWheelEvent2(0, C.kCGScrollEventUnitPixel, 2, C.int32_t(-a.DeltaY), C.int32_t(-a.DeltaX), 0)
	if e == 0 {
		return errEvent
	}
	C.CGEventSetLocation(e, d.point(x, y))
	return d.post(e, desktopModifiers(d.Keys))
}

type mouseEvents struct {
	button         C.CGMouseButton
	down, drag, up C.CGEventType
}

var mouseKinds = map[string]mouseEvents{
	"left":   {C.kCGMouseButtonLeft, C.kCGEventLeftMouseDown, C.kCGEventLeftMouseDragged, C.kCGEventLeftMouseUp},
	"middle": {C.kCGMouseButtonCenter, C.kCGEventOtherMouseDown, C.kCGEventOtherMouseDragged, C.kCGEventOtherMouseUp},
	"right":  {C.kCGMouseButtonRight, C.kCGEventRightMouseDown, C.kCGEventRightMouseDragged, C.kCGEventRightMouseUp},
}

func (d *desktopDriver) sendMouse(kind C.CGEventType, button C.CGMouseButton, x, y, count int) error {
	e := C.CGEventCreateMouseEvent(0, kind, d.point(x, y), button)
	if e == 0 {
		return errEvent
	}
	C.CGEventSetIntegerValueField(e, C.kCGMouseEventClickState, C.int64_t(count))
	if err := d.post(e, desktopModifiers(d.Keys)); err != nil {
		return err
	}
	d.x, d.y = x, y
	return nil
}
func (d *desktopDriver) gesture(ctx context.Context, a Action) (err error) {
	visible := func(x, y int) bool { return bool(C.ah_visible(d.window, C.int(x), C.int(y))) }
	if !visible(a.X, a.Y) {
		return errCovered
	}
	button := a.Button
	if button == "" {
		button = "left"
	}
	times := 1
	switch a.Action {
	case "right_click":
		button = "right"
	case "middle_click":
		button = "middle"
	case "double_click":
		times = 2
	case "triple_click":
		times = 3
	case "move":
		if d.Button == "" {
			return d.sendMouse(C.kCGEventMouseMoved, C.kCGMouseButtonLeft, a.X, a.Y, 0)
		}
		held := mouseKinds[d.Button]
		return d.sendMouse(held.drag, held.button, a.X, a.Y, 1)
	}
	m, ok := mouseKinds[button]
	if !ok {
		return errEvent
	}
	switch a.Action {
	case "mouse_down", "mouse_up":
		kind := m.down
		if a.Action == "mouse_up" {
			kind = m.up
		}
		if err := d.sendMouse(kind, m.button, a.X, a.Y, 1); err != nil {
			return err
		}
		return d.Held.Update(a)
	case "long_press", "drag", "swipe":
		if a.Action != "long_press" && !visible(a.ToX, a.ToY) {
			return errCovered
		}
		if err := d.sendMouse(m.down, m.button, a.X, a.Y, 1); err != nil {
			return err
		}
		defer func() { err = errors.Join(err, d.sendMouse(m.up, m.button, d.x, d.y, 1)) }()
		duration := time.Duration(a.DurationMS) * time.Millisecond
		if a.Action == "long_press" {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(duration):
				return nil
			}
		}
		if duration == 0 {
			duration = 180 * time.Millisecond
		}
		start := time.Now()
		for i := 1; i <= 16; i++ {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Until(start.Add(duration * time.Duration(i) / 16))):
			}
			if err := d.verify(ctx); err != nil {
				return err
			}
			x, y := a.X+(a.ToX-a.X)*i/16, a.Y+(a.ToY-a.Y)*i/16
			if !visible(x, y) {
				return errCovered
			}
			if err := d.sendMouse(m.drag, m.button, x, y, 1); err != nil {
				return err
			}
		}
		return nil
	}
	for i := 1; i <= times; i++ {
		if i > 1 {
			if err := d.verify(ctx); err != nil {
				return err
			}
			if !visible(a.X, a.Y) {
				return errCovered
			}
		}
		if err := d.sendMouse(m.down, m.button, a.X, a.Y, i); err != nil {
			return err
		}
		if err := d.sendMouse(m.up, m.button, a.X, a.Y, i); err != nil {
			return err
		}
	}
	return nil
}

// Send releases only to the originally bound process and never redirect them
// to the newly foreground application if focus changed.
func (d *desktopDriver) ReleaseInputs() (bool, error) {
	if d.Held.Empty() {
		return false, nil
	}
	desktopBusy <- struct{}{}
	defer func() {
		if desktopOwner == d {
			desktopOwner = nil
		}
		<-desktopBusy
	}()
	var err error
	if d.Button != "" {
		m := mouseKinds[d.Button]
		err = d.sendMouse(m.up, m.button, d.x, d.y, 1)
		d.Button = ""
	}
	for _, k := range slices.Backward(d.Keys) {
		err = errors.Join(err, d.keyEvent(k, false, 0))
		d.Keys = d.Keys[:len(d.Keys)-1]
	}
	return true, err
}
