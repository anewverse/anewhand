package anewhand

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

var aliases = func() map[string]string {
	m := map[string]string{
		"ctrl": "Control", "controlormeta": "Control", "cmd": "Meta", "command": "Meta", "win": "Meta", "super": "Meta", "option": "Alt",
		"esc": "Escape", "return": "Enter", "bksp": "Backspace", "forwarddelete": "Delete", "del": "Delete", "ins": "Insert", "pgup": "PageUp", "pgdn": "PageDown",
		"left": "ArrowLeft", "up": "ArrowUp", "right": "ArrowRight", "down": "ArrowDown", "spacebar": "Space", " ": "Space",
		"hyphen": "-", "ctrlleft": "Control", "ctrlright": "ControlRight",
		"minus": "-", "dash": "-", "subtract": "-", "plus": "+", "equal": "=", "equals": "=", "period": ".", "dot": ".", "comma": ",", "slash": "/", "semicolon": ";", "quote": "'", "backslash": "\\", "bracketleft": "[", "bracketright": "]", "backquote": "\x60",
	}
	for _, k := range strings.Fields("Control Shift Alt Meta Enter Tab Escape Backspace Delete Home End ArrowUp ArrowDown ArrowLeft ArrowRight PageUp PageDown Insert Space") {
		m[strings.ToLower(k)] = k
	}
	for _, k := range strings.Fields("Control Shift Alt Meta") {
		m[strings.ToLower(k)+"left"] = k
		m[strings.ToLower(k)+"right"] = k + "Right"
	}
	for _, k := range strings.Fields("CapsLock AltGraph ContextMenu PrintScreen ScrollLock Pause NumLock NumpadDivide NumpadMultiply NumpadSubtract NumpadAdd NumpadDecimal NumpadEnter AudioVolumeMute AudioVolumeDown AudioVolumeUp MediaTrackNext MediaTrackPrevious MediaPlayPause") {
		m[strings.ToLower(k)] = k
	}
	for i := 1; i <= 12; i++ {
		m[fmt.Sprintf("f%d", i)] = fmt.Sprintf("F%d", i)
	}
	for _, r := range "abcdefghijklmnopqrstuvwxyz" {
		m["key"+string(r)] = string(r)
	}
	for _, r := range "0123456789" {
		m["digit"+string(r)] = string(r)
		m["numpad"+string(r)] = "Numpad" + string(r)
	}
	return m
}()

// Modifier returns the logical flag for a normalized left or right key.
func Modifier(k string) string {
	if k == "AltGraph" {
		return "Alt"
	}
	base := strings.TrimSuffix(k, "Right")
	switch base {
	case "Control", "Shift", "Alt", "Meta":
		return base
	}
	return ""
}

// ParseChord accepts common key names and aliases. Only modifiers may precede
// the primary key. Literal plus is "+" or the final "+" in "Control++".
func ParseChord(chord string) ([]string, error) {
	if len(chord) == 0 || len(chord) > 80 {
		return nil, errors.New("invalid key length")
	}
	if chord == "+" || strings.HasSuffix(chord, "++") {
		chord = chord[:len(chord)-1] + "plus"
	}
	parts := strings.Split(chord, "+")
	for i := 0; i+1 < len(parts); i++ {
		if strings.EqualFold(parts[i], "page") || strings.EqualFold(parts[i], "arrow") {
			parts[i] += parts[i+1]
			parts = slices.Delete(parts, i+1, i+2)
		}
	}
	if len(parts) > 5 {
		return nil, errors.New("too many keys")
	}
	for i, p := range parts {
		k := strings.ToLower(strings.TrimSpace(p))
		if p == " " {
			k = "space"
		}
		if len(k) > 1 {
			k = strings.NewReplacer(" ", "", "_", "", "-", "").Replace(k)
		}
		if alias, ok := aliases[k]; ok {
			k = alias
		} else if len(k) != 1 || k[0] < '!' || k[0] > '~' {
			return nil, fmt.Errorf("unsupported key %q", p)
		}
		if i < len(parts)-1 {
			k = Modifier(k)
		}
		if k == "" || slices.Contains(parts[:i], k) {
			return nil, errors.New("invalid chord")
		}
		parts[i] = k
	}
	return parts, nil
}
