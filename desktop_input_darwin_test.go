//go:build darwin && cgo

package anewhand

import (
	"errors"
	"slices"
	"testing"
)

func TestNativeInputMapping(t *testing.T) {
	d := &desktopDriver{}
	for _, k := range []string{"cmd+shift+4", "ctrl++", "alt+f12", "Shift+Tab", "Escape", "Meta+[", "PageDown", "KeyW", "digit0", "ArrowUp"} {
		if err := d.CheckAction(Action{Action: "hotkey", Key: k}); err != nil {
			t.Fatal(k, err)
		}
	}
	for _, k := range aliases {
		// These DOM key names don't have a window-scoped macOS binding.
		if slices.Contains([]string{"ContextMenu", "PrintScreen", "ScrollLock", "Pause", "AudioVolumeMute", "AudioVolumeDown", "AudioVolumeUp", "MediaTrackNext", "MediaTrackPrevious", "MediaPlayPause"}, k) {
			if err := d.CheckAction(Action{Action: "hotkey", Key: k}); err == nil {
				t.Fatal("allowed system key", k)
			}
			continue
		}
		if _, _, err := virtualKey(k); err != nil {
			t.Fatal(k, err)
		}
	}
	for k := byte(33); k <= 126; k++ {
		keys, err := ParseChord(string(k))
		if err != nil {
			t.Fatal(k, err)
		}
		if _, _, err := virtualKey(keys[0]); err != nil {
			t.Fatal(k, err)
		}
	}
	if code, shift, err := virtualKey("+"); err != nil || !shift || code != virtualKeys["="] {
		t.Fatal(code, shift, err)
	}
	if desktopModifiers([]string{"Meta", "Shift"}) != desktopModifiers([]string{"Meta"})|desktopModifiers([]string{"Shift"}) {
		t.Fatal("key flags")
	}
	if err := d.CheckAction(Action{Action: "hotkey", Key: "volume-down"}); err == nil {
		t.Fatal("invalid shortcut")
	}
	if slices.Contains(d.ExtraActions(), "launch") || slices.Contains(d.ExtraActions(), "open_app") {
		t.Fatal("window driver may not change its own target")
	}
}

// The zero-valued driver has no PID. Exercise event allocation and release
// without ever reaching CGEventPostToPid or requesting desktop permissions.
func TestNativeInputUnbound(t *testing.T) {
	d := &desktopDriver{}
	if err := d.post(0, 0); !errors.Is(err, errEvent) {
		t.Fatal(err)
	}
	if err := d.press("Control+a"); !errors.Is(err, ErrAuthorization) && !errors.Is(err, errEvent) {
		t.Fatal(err)
	}
	d.Button = "left"
	d.Keys = []string{"Shift", "w"}
	changed, err := d.ReleaseInputs()
	if !changed || !d.Empty() || (!errors.Is(err, ErrAuthorization) && !errors.Is(err, errEvent)) {
		t.Fatal(changed, err)
	}
	if changed, err = d.ReleaseInputs(); changed || err != nil {
		t.Fatal(changed, err)
	}
}
