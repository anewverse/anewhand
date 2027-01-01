package anewhand

import (
	"context"
	"errors"
	"slices"
)

// Held tracks the input state owned by one driver, never the user's physical
// keyboard. State transitions can be simulated before dispatching any event.
type Held struct {
	Keys   []string
	Button string
}

func (h Held) Empty() bool { return len(h.Keys) == 0 && h.Button == "" }

func (h Held) CheckSequence(actions []Action) error {
	h.Keys = slices.Clone(h.Keys)
	for _, a := range actions {
		if err := h.Update(a); err != nil {
			return err
		}
	}
	return nil
}

func (h *Held) Update(a Action) error {
	// Only an explicit paste chord can be redirected to the session's private
	// clipboard. Do not let a held modifier turn a later key into a system paste.
	if a.Action == "key_down" || a.Action == "key" || a.Action == "hotkey" {
		parts, err := ParseChord(a.Key)
		if err != nil {
			return err
		}
		key := parts[len(parts)-1]
		ctrl := func(keys []string) bool {
			return slices.ContainsFunc(keys, func(k string) bool { return Modifier(k) == "Control" || Modifier(k) == "Meta" })
		}
		shift := func(keys []string) bool {
			return slices.ContainsFunc(keys, func(k string) bool { return Modifier(k) == "Shift" })
		}
		if key == "v" && (ctrl(h.Keys) || ctrl(parts)) && !(a.Action == "hotkey" && (a.Key == "Control+v" || a.Key == "Meta+v")) ||
			key == "Insert" && (shift(h.Keys) || shift(parts)) {
			return errors.New("computer_use: use explicit Control+v or Meta+v to paste from the session clipboard")
		}
	}
	switch a.Action {
	case "key_down":
		if slices.Contains(h.Keys, a.Key) || len(h.Keys) >= 8 {
			return errors.New("computer_use: key already held or too many keys")
		}
		h.Keys = append(h.Keys, a.Key)
	case "key_up":
		i := slices.Index(h.Keys, a.Key)
		if i < 0 {
			return errors.New("computer_use: key not held by session")
		}
		h.Keys = slices.Delete(h.Keys, i, i+1)
	case "mouse_down":
		if h.Button != "" {
			return errors.New("computer_use: mouse already held")
		}
		h.Button = a.Button
	case "mouse_up":
		if h.Button == "" || h.Button != a.Button {
			return errors.New("computer_use: mouse button not held by session")
		}
		h.Button = ""
	case "navigate_back", "navigate_home", "launch", "open_app", "select_option":
		if !h.Empty() {
			return errors.New("computer_use: release input before navigating or selecting")
		}
	case "click", "right_click", "middle_click", "double_click", "triple_click", "long_press", "drag", "swipe":
		if h.Button != "" {
			return errors.New("computer_use: release mouse first")
		}
	case "key", "hotkey":
		parts, _ := ParseChord(a.Key)
		if len(parts) > 0 && slices.Contains(h.Keys, parts[len(parts)-1]) {
			return errors.New("computer_use: release held key before pressing it again")
		}
	}
	return nil
}

// ReleaseInputs is for cancellation, interruption and the end of a task.
// A release is cleanup, never an additional model-authorized operation.
func (s *Session) ReleaseInputs() error {
	if err := s.lock(context.Background()); err != nil {
		return err
	}
	defer func() { <-s.gate }()
	return s.releaseLocked()
}
func (s *Session) releaseLocked() error {
	if d, ok := s.driver.(interface{ ReleaseInputs() (bool, error) }); ok {
		changed, err := d.ReleaseInputs()
		if changed {
			s.latest = Frame{}
		}
		if err != nil {
			s.uncertain = true
			return errors.Join(ErrUncertain, err)
		}
	}
	return nil
}
