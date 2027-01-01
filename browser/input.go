package browser

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/anewverse/anewhand"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

func (d *driver) ExtraActions() []string {
	names := []string{"triple_click", "right_click", "middle_click", "long_press", "mouse_down", "mouse_up", "hotkey", "key_down", "key_up", "swipe", "copy", "select_option"}
	if !d.local {
		names = append(names, "navigate_back", "navigate_home", "launch", "get_url")
	}
	if len(d.apps) > 0 {
		names = append(names, "open_app")
	}
	return names
}

func (d *driver) CheckAction(a anewhand.Action) error {
	switch a.Action {
	case "open_app":
		if _, ok := d.apps[a.App]; !ok {
			return errors.New("browser: app not registered")
		}
	case "launch":
		if d.local || origin(a.URL) == "" || origin(a.URL) != origin(d.target) {
			return errors.New("browser: destination outside the original site")
		}
	case "hotkey", "key_down", "key_up":
		parts, err := anewhand.ParseChord(a.Key)
		if err != nil {
			return err
		}
		for _, k := range parts {
			if chromeKey(k) == "" {
				return fmt.Errorf("browser: unknown key %q", k)
			}
		}
	}
	return nil
}

func (d *driver) prepare(ctx context.Context, a anewhand.Action) error {
	if a.Action == "select_option" {
		return d.validateChoice(ctx, a.Index)
	}
	d.selection = nil
	if a.Action == "navigate_back" || a.Action == "hotkey" && a.Key == "Alt+ArrowLeft" {
		history, err := chromedp.Call(ctx, page.GetNavigationHistory, cdp.Empty{})
		if err != nil {
			return err
		}
		i := history.CurrentIndex
		if d.local || i <= 0 || i >= int64(len(history.Entries)) || origin(history.Entries[i-1].URL) != d.site {
			return errors.New("browser: no previous page on the selected site")
		}
	}
	if a.Action == "hotkey" && (a.Key == "Control+v" || a.Key == "Meta+v") && d.clipboard == "" {
		return errors.New("browser: session clipboard empty")
	}
	if d.extended && a.Action == "click" {
		// A model may hit the edge instead of the exact label center. Check
		// the actual hit node only on views that contain a select.
		for _, el := range d.last.Elements {
			if el.Role == "select" {
				return d.prepareChoice(ctx, a.X, a.Y)
			}
		}
	}
	return nil
}

func (d *driver) apply(ctx context.Context, a anewhand.Action) (string, error) {
	x, y := a.X, a.Y
	switch a.Action {
	case "click", "double_click", "triple_click", "right_click", "middle_click":
		if d.selection != nil {
			return d.focusChoice(ctx)
		}
		button := a.Button
		if button == "" {
			button = "left"
		}
		n := 1
		switch a.Action {
		case "double_click":
			n = 2
		case "triple_click":
			n = 3
		case "right_click":
			button = "right"
		case "middle_click":
			button = "middle"
		}
		for i := 1; i <= n; i++ {
			if d.mobile && button == "left" && n == 1 {
				return "", chromedp.Do(ctx, chromedp.TapXY(d.css(x, y)))
			}
			if err := d.mouse(ctx, chromedp.MousePressed, x, y, button, i); err != nil {
				return "", err
			}
			if err := d.mouse(ctx, chromedp.MouseReleased, x, y, button, i); err != nil {
				return "", err
			}
		}
		return "", nil
	case "mouse_down", "mouse_up":
		kind := chromedp.MousePressed
		if a.Action == "mouse_up" {
			kind = chromedp.MouseReleased
		}
		if err := d.mouse(ctx, kind, x, y, a.Button, 1); err != nil {
			return "", err
		}
		return "", d.Held.Update(a)
	case "move":
		return "", d.mouse(ctx, chromedp.MouseMoved, x, y, d.Button, 0)
	case "drag", "swipe", "long_press":
		return "", d.gesture(ctx, a)
	case "type":
		_, err := chromedp.Call(ctx, input.InsertText, input.InsertTextParams{Text: a.Text})
		return "", err
	case "scroll":
		if !a.At {
			x, y = d.w/2, d.h/2
		}
		if d.mobile {
			return "", d.scrollTouch(ctx, x, y, a.DeltaX, a.DeltaY)
		}
		// Both deltas are required, including zero for the stationary axis.
		wheel := cdp.Command[map[string]any, cdp.Empty]{Method: input.CommandDispatchMouseEvent}
		_, err := chromedp.Call(ctx, wheel, map[string]any{"type": "mouseWheel", "x": x, "y": y, "deltaX": a.DeltaX, "deltaY": a.DeltaY, "modifiers": modifiers(d.Keys)})
		return "", err
	case "key_down", "key_up":
		if err := d.keyState(ctx, a.Key, a.Action == "key_down"); err != nil {
			return "", err
		}
		return "", d.Held.Update(a)
	case "key", "hotkey":
		switch a.Key {
		case "Control+v", "Meta+v":
			_, err := chromedp.Call(ctx, input.InsertText, input.InsertTextParams{Text: d.clipboard})
			return "", err
		case "Alt+ArrowLeft":
			return "", d.back(ctx)
		case "Alt+Home":
			return "", chromedp.Do(ctx, chromedp.KeyEvent(kb.Home))
		case "F5":
			return "", chromedp.Do(ctx, chromedp.Reload())
		}
		return "", d.chord(ctx, a.Key)
	case "copy":
		d.clipboard = a.Text
		return "Text stored in session clipboard", nil
	case "navigate_back":
		return "", d.back(ctx)
	case "open_app", "launch", "navigate_home":
		dest := d.target
		if a.Action == "launch" {
			dest = a.URL
		}
		if a.Action == "open_app" {
			dest = d.apps[a.App]
		}
		d.site = origin(dest)
		return "", chromedp.Do(ctx, chromedp.Navigate(dest))
	case "select_option":
		return d.choose(ctx, a.Index)
	case "get_url":
		tree, err := chromedp.Call(ctx, page.GetFrameTree, cdp.Empty{})
		if err != nil {
			return "", err
		}
		if tree.FrameTree == nil || tree.FrameTree.Frame == nil || origin(tree.FrameTree.Frame.URL) != d.site {
			return "", anewhand.ErrStale
		}
		return tree.FrameTree.Frame.URL, nil
	}
	return "", errors.New("browser: unsupported action")
}

// BFCache restores and same-document navigation need not emit a load event.
// Confirm the exact same-origin history entry instead of waiting for load.
func (d *driver) back(ctx context.Context) error {
	h, err := chromedp.Call(ctx, page.GetNavigationHistory, cdp.Empty{})
	if err != nil {
		return err
	}
	if h.CurrentIndex <= 0 || h.CurrentIndex >= int64(len(h.Entries)) {
		return anewhand.ErrStale
	}
	prev := h.Entries[h.CurrentIndex-1]
	if origin(prev.URL) != d.site || d.local {
		return anewhand.ErrStale
	}
	if _, err := chromedp.Call(ctx, page.NavigateToHistoryEntry, page.NavigateToHistoryEntryParams{EntryID: prev.ID}); err != nil {
		return err
	}
	for {
		now, err := chromedp.Call(ctx, page.GetNavigationHistory, cdp.Empty{})
		if err != nil {
			return err
		}
		if i := now.CurrentIndex; i >= 0 && i < int64(len(now.Entries)) && now.Entries[i].ID == prev.ID {
			return d.check(ctx)
		}
		if err := pause(ctx, 15*time.Millisecond); err != nil {
			return err
		}
	}
}

func pause(ctx context.Context, duration time.Duration) error {
	if duration <= 0 {
		return ctx.Err()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(duration):
		return nil
	}
}

func (d *driver) mouse(ctx context.Context, kind input.DispatchMouseEventType, x, y int, button string, count int) error {
	buttons := int64(0)
	if kind != chromedp.MouseReleased {
		switch button {
		case "left":
			buttons = 1
		case "right":
			buttons = 2
		case "middle":
			buttons = 4
		}
	}
	px, py := d.css(x, y)
	_, err := chromedp.Call(ctx, input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: kind, X: px, Y: py, Button: input.MouseButton(button), Buttons: buttons, ClickCount: int64(count), Modifiers: modifiers(d.Keys)})
	if err == nil {
		d.x, d.y = x, y
	}
	return err
}

func (d *driver) touch(ctx context.Context, kind input.DispatchTouchEventType, x, y int) error {
	pts := []*input.TouchPoint{}
	if kind != input.DispatchTouchEventTypeTouchEnd && kind != input.DispatchTouchEventTypeTouchCancel {
		px, py := d.css(x, y)
		pts = append(pts, &input.TouchPoint{X: px, Y: py, ID: new(0.0), Force: new(1.0), RadiusX: new(1.0), RadiusY: new(1.0)})
	}
	_, err := chromedp.Call(ctx, input.DispatchTouchEvent, input.DispatchTouchEventParams{Type: kind, TouchPoints: pts})
	return err
}

func (d *driver) gesture(ctx context.Context, a anewhand.Action) (err error) {
	x, y := a.X, a.Y
	button := a.Button
	if button == "" {
		button = "left"
	}
	useTouch := d.mobile && button == "left"
	if useTouch {
		err = d.touch(ctx, input.DispatchTouchEventTypeTouchStart, x, y)
	} else {
		err = d.mouse(ctx, chromedp.MousePressed, x, y, button, 1)
	}
	if err != nil {
		return err
	}
	defer func() {
		release, cancel := context.WithTimeout(d.ctx, time.Second)
		defer cancel()
		if useTouch {
			kind := input.DispatchTouchEventTypeTouchEnd
			if err != nil {
				kind = input.DispatchTouchEventTypeTouchCancel
			}
			err = errors.Join(err, d.touch(release, kind, x, y))
		} else {
			err = errors.Join(err, d.mouse(release, chromedp.MouseReleased, x, y, button, 1))
		}
	}()
	duration := time.Duration(a.DurationMS) * time.Millisecond
	if a.Action == "long_press" {
		return pause(ctx, duration)
	}
	if duration == 0 && a.Action == "swipe" {
		duration = 180 * time.Millisecond
	}
	start := time.Now()
	for i := 1; i <= 16; i++ {
		if err = pause(ctx, time.Until(start.Add(duration*time.Duration(i)/16))); err != nil {
			return err
		}
		x, y = a.X+(a.ToX-a.X)*i/16, a.Y+(a.ToY-a.Y)*i/16
		if useTouch {
			err = d.touch(ctx, input.DispatchTouchEventTypeTouchMove, x, y)
		} else {
			err = d.mouse(ctx, chromedp.MouseMoved, x, y, button, 0)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (d *driver) scrollTouch(ctx context.Context, x, y, dx, dy int) error {
	// One finger stroke, clipped inside the visible page.
	a := anewhand.Action{Action: "swipe", X: x, Y: y, ToX: max(1, min(d.w-2, x-dx)), ToY: max(1, min(d.h-2, y-dy)), DurationMS: 220}
	return d.gesture(ctx, a)
}

var keyCodes = map[string]string{
	"Enter": kb.Enter, "Tab": kb.Tab, "Backspace": kb.Backspace, "Escape": kb.Escape, "Space": " ", "Delete": kb.Delete, "Home": kb.Home, "End": kb.End,
	"ArrowUp": kb.ArrowUp, "ArrowDown": kb.ArrowDown, "ArrowLeft": kb.ArrowLeft, "ArrowRight": kb.ArrowRight,
	"PageUp": kb.PageUp, "PageDown": kb.PageDown, "Insert": kb.Insert, "Control": kb.Control, "Shift": kb.Shift, "Alt": kb.Alt, "Meta": kb.Meta,
	"F1": kb.F1, "F2": kb.F2, "F3": kb.F3, "F4": kb.F4, "F5": kb.F5, "F6": kb.F6, "F7": kb.F7, "F8": kb.F8, "F9": kb.F9, "F10": kb.F10, "F11": kb.F11, "F12": kb.F12,
	"CapsLock": kb.CapsLock, "NumLock": kb.NumLock, "ScrollLock": kb.ScrollLock, "Pause": kb.Pause, "ContextMenu": kb.ContextMenu, "PrintScreen": kb.PrintScreen,
	"AudioVolumeMute": kb.AudioVolumeMute, "AudioVolumeDown": kb.AudioVolumeDown, "AudioVolumeUp": kb.AudioVolumeUp, "MediaTrackNext": kb.MediaTrackNext, "MediaTrackPrevious": kb.MediaTrackPrevious, "MediaPlayPause": kb.MediaPlayPause,
	"NumpadDivide": "/", "NumpadMultiply": "*", "NumpadSubtract": "-", "NumpadAdd": "+", "NumpadDecimal": ".", "NumpadEnter": kb.Enter,
}

func chromeKey(key string) string {
	if len(key) == 1 {
		return key
	}
	if mod := anewhand.Modifier(key); mod != "" {
		return keyCodes[mod]
	}
	if s, ok := strings.CutPrefix(key, "Numpad"); ok && len(s) == 1 && s[0] >= '0' && s[0] <= '9' {
		return s
	}
	return keyCodes[key]
}

// Distinguish right-side modifiers and numeric keypad positions for games
// that use KeyboardEvent.code rather than the logical character.
func keyEvents(k string) []*input.DispatchKeyEventParams {
	r, _ := utf8.DecodeRuneInString(chromeKey(k))
	events := kb.Encode(r)
	for _, e := range events {
		if mod := anewhand.Modifier(k); mod != "" {
			e.Location = 1
			if strings.HasSuffix(k, "Right") || k == "AltGraph" {
				e.Location = 2
				e.Code = mod + "Right"
				e.WindowsVirtualKeyCode++
				if k == "AltGraph" {
					e.Key = k
				}
			}
		}
		if strings.HasPrefix(k, "Numpad") {
			e.Code = k
			e.IsKeypad = new(true)
			e.Modifiers = 0
			if e.Type != input.DispatchKeyEventTypeChar {
				if len(k) == 7 {
					e.WindowsVirtualKeyCode = 96 + int64(k[6]-'0')
				} else {
					e.WindowsVirtualKeyCode = map[string]int64{"NumpadDivide": 111, "NumpadMultiply": 106, "NumpadSubtract": 109, "NumpadAdd": 107, "NumpadDecimal": 110, "NumpadEnter": 13}[k]
				}
			}
		}
	}
	return events
}

func modifiers(keys []string) int64 {
	var m int64
	for _, k := range keys {
		switch anewhand.Modifier(k) {
		case "Alt":
			m |= 1
		case "Control":
			m |= 2
		case "Meta":
			m |= 4
		case "Shift":
			m |= 8
		}
	}
	return m
}

func (d *driver) keyState(ctx context.Context, k string, down bool) error {
	events := keyEvents(k)
	e := events[0]
	m := modifiers(d.Keys)
	if !down {
		e = events[len(events)-1]
		if !slices.ContainsFunc(d.Keys, func(held string) bool { return held != k && anewhand.Modifier(held) == anewhand.Modifier(k) }) {
			m &^= modifiers([]string{k})
		}
	} else {
		m |= modifiers([]string{k})
	}
	e.Modifiers |= m
	_, err := chromedp.Call(ctx, input.DispatchKeyEvent, *e)
	return err
}

func (d *driver) chord(ctx context.Context, key string) error {
	parts, err := anewhand.ParseChord(key)
	if err != nil {
		return err
	}
	k := parts[len(parts)-1]
	mods := modifiers(d.Keys) | modifiers(parts[:len(parts)-1])
	// Chromium's select-all accelerator differs between macOS and Linux.
	if k == "a" && (mods == 2 || mods == 4) {
		for _, kind := range []input.DispatchKeyEventType{input.DispatchKeyEventTypeRawKeyDown, input.DispatchKeyEventTypeKeyUp} {
			e := input.DispatchKeyEventParams{Type: kind, Key: "a", Code: "KeyA", Modifiers: mods}
			if kind == input.DispatchKeyEventTypeRawKeyDown {
				e.Commands = []string{"selectAll"}
			}
			if _, err := chromedp.Call(ctx, input.DispatchKeyEvent, e); err != nil {
				return err
			}
		}
		return nil
	}
	if mods == 8 && len(k) == 1 {
		k = strings.ToUpper(k)
	}
	for _, e := range keyEvents(k) {
		// A shortcut must not insert the printable character as well.
		if e.Type == input.DispatchKeyEventTypeChar && mods&7 != 0 {
			continue
		}
		e.Modifiers |= mods
		if _, err := chromedp.Call(ctx, input.DispatchKeyEvent, *e); err != nil {
			return err
		}
	}
	return nil
}

func (d *driver) ReleaseInputs() (bool, error) {
	if d.Held.Empty() {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(d.ctx, time.Second)
	defer cancel()
	var err error
	if d.Button != "" {
		err = d.mouse(ctx, chromedp.MouseReleased, d.x, d.y, d.Button, 1)
		d.Button = ""
	}
	for _, k := range slices.Backward(d.Keys) {
		err = errors.Join(err, d.keyState(ctx, k, false))
		d.Keys = d.Keys[:len(d.Keys)-1]
	}
	return true, err
}
