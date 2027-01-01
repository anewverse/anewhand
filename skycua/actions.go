package skycua

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/anewverse/anewhand"
)

// Capabilities limits both prediction heads to operations the host granted.
// A handoff may also return an explicit terminal instead of a device event.
func Capabilities(s *anewhand.Session) []string {
	caps := []string{"done", "fail", "take_note"}
	for _, name := range s.Actions() {
		switch name {
		case "move":
			name = "hover"
		case "launch":
			caps = append(caps, "goto")
		}
		caps = append(caps, name)
	}
	return caps
}

type cursor struct {
	x, y  int
	known bool
}
type commands struct {
	cursor
	raw   []json.RawMessage
	notes []string
}

type obj = map[string]any

func (cmd *commands) add(f anewhand.Frame, kind string, params obj) error {
	if len(cmd.raw) >= 128 {
		return errors.New("skycua: too many operations in one plan")
	}
	if params == nil {
		params = obj{}
	}
	params["action"] = kind
	if kind != "screenshot" {
		params["frame"] = f.FrameID
	}
	b, err := json.Marshal(params)
	if err != nil {
		return err
	}
	cmd.raw = append(cmd.raw, b)
	return nil
}

// Translate the whole proposal before touching the device. Frame-sensitive
// checks (site, focus and controls) still run again at each dispatch.
func compile(plan Plan, f anewhand.Frame, domain string, c cursor) (commands, error) {
	cmd := commands{cursor: c}
	if err := plan.validate(); err != nil {
		return commands{}, err
	}
	for _, a := range plan.Actions {
		for range max(1, a.Repeat) {
			if err := cmd.expand(f, domain, a); err != nil {
				return commands{}, fmt.Errorf("skycua %s: %w", a.Kind, err)
			}
		}
	}
	return cmd, nil
}

func (cmd *commands) expand(f anewhand.Frame, domain string, a Action) error {
	if a.Ref != 0 {
		if a.Ref > len(f.Elements) {
			return anewhand.ErrStale
		}
		el := f.Elements[a.Ref-1]
		cmd.cursor = cursor{el.X, el.Y, true}
		return cmd.add(f, "click", obj{"ref": a.Ref})
	}
	at := func() (obj, error) {
		if a.Point != nil {
			x, y, err := a.Point.Pixels(domain, f.Width, f.Height)
			if err != nil {
				return nil, err
			}
			cmd.cursor = cursor{x, y, true}
		}
		if !cmd.known {
			return nil, errors.New("no previous pointer position")
		}
		return obj{"x": cmd.x, "y": cmd.y}, nil
	}
	duration := func(def int) int {
		if a.DurationMS != nil {
			return *a.DurationMS
		}
		return def
	}
	key := func(k string) error {
		parts, err := anewhand.ParseChord(k)
		if err != nil {
			return err
		}
		k = strings.Join(parts, "+")
		kind := "hotkey"
		switch k {
		case "ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight", "Enter", "Tab", "Escape", "Backspace", "Space", "Home", "End", "Delete", "Control+a", "Shift+Tab":
			kind = "key"
		}
		return cmd.add(f, kind, obj{"key": k})
	}
	switch a.Kind {
	case "click", "double_click", "triple_click", "middle_click", "right_click", "hover", "mouse_down", "mouse_up", "long_press", "drag", "swipe", "scroll":
		if a.Kind == "scroll" || a.Kind == "swipe" && a.EndPoint == nil {
			args := obj{}
			if a.Point != nil || cmd.known {
				var err error
				args, err = at()
				if err != nil {
					return err
				}
			}
			count := 3
			if a.Amount != nil {
				count = *a.Amount
			}
			if count < 0 || count > 4096 {
				return errors.New("invalid scroll amount")
			}
			if count == 0 {
				return cmd.add(f, "screenshot", nil)
			}
			n := min(count*100, 4096)
			if domain == "mobile" {
				n = f.Height * 2 / 3
				if a.Direction == "left" || a.Direction == "right" {
					n = f.Width * 2 / 3
				}
			}
			args["delta_y"] = 0
			switch a.Direction {
			case "up":
				args["delta_y"] = -n
			case "down":
				args["delta_y"] = n
			case "left":
				args["delta_x"] = -n
			case "right":
				args["delta_x"] = n
			default:
				return errors.New("invalid scroll direction")
			}
			return cmd.add(f, "scroll", args)
		}
		if a.Kind == "hover" && a.Point == nil {
			return errors.New("missing point")
		}
		args, err := at()
		if err != nil {
			return err
		}
		kind := a.Kind
		if a.Button != "" && slices.Contains([]string{"long_press", "drag", "swipe", "double_click", "triple_click"}, kind) {
			args["button"] = a.Button
		}
		switch kind {
		case "hover":
			kind = "move"
		case "click":
			if a.Button == "right" || a.Button == "middle" {
				kind = a.Button + "_click"
			}
		case "mouse_down", "mouse_up":
			if a.Button != "" {
				args["button"] = a.Button
			}
		case "drag", "swipe":
			if a.EndPoint == nil {
				return errors.New("missing end point")
			}
			x, y, err := a.EndPoint.Pixels(domain, f.Width, f.Height)
			if err != nil {
				return err
			}
			args["to_x"], args["to_y"] = x, y
			cmd.cursor = cursor{x, y, true}
			if a.DurationMS != nil && *a.DurationMS > 0 {
				args["duration_ms"] = *a.DurationMS
			}
		case "long_press":
			def := 1500
			if domain == "desktop" {
				def = 600
			}
			args["duration_ms"] = max(1, duration(def))
		}
		return cmd.add(f, kind, args)
	case "type":
		if a.Select && domain != "mobile" {
			return errors.New("use select_option for a dropdown")
		}
		if a.Point != nil {
			args, err := at()
			if err != nil {
				return err
			}
			if err := cmd.add(f, "click", args); err != nil {
				return err
			}
		}
		if a.Clear || a.Select {
			if err := key("Control+a"); err != nil {
				return err
			}
			if err := key("Backspace"); err != nil {
				return err
			}
		}
		text := strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(a.Text)
		for i, chunk := range strings.Split(text, "\n") {
			if i > 0 {
				if err := key("Enter"); err != nil {
					return err
				}
			}
			runes := []rune(chunk)
			for len(runes) > 0 {
				n := min(len(runes), 4096)
				if err := cmd.add(f, "type", obj{"text": string(runes[:n])}); err != nil {
					return err
				}
				runes = runes[n:]
			}
		}
		if a.Enter && !(domain == "desktop" && strings.HasSuffix(text, "\n")) {
			return key("Enter")
		}
		if text == "" && !a.Clear && !a.Select && a.Point == nil {
			return cmd.add(f, "screenshot", nil)
		}
		return nil
	case "key", "hotkey", "key_down", "key_up":
		if len(a.Keys) > 0 && a.Key != "" {
			return errors.New("use either key or keys")
		}
		keys := a.Keys
		if len(keys) == 0 {
			keys = []string{a.Key}
		}
		if a.Kind == "key" || a.Kind == "hotkey" {
			return key(strings.Join(keys, "+"))
		}
		for _, k := range keys {
			parts, err := anewhand.ParseChord(k)
			if err != nil {
				return err
			}
			for _, p := range parts {
				if err := cmd.add(f, a.Kind, obj{"key": p}); err != nil {
					return err
				}
			}
		}
		return nil
	case "wait":
		if duration(1000) == 0 {
			return cmd.add(f, "screenshot", nil)
		}
		return cmd.add(f, "wait", obj{"duration_ms": duration(1000)})
	case "get_url", "screenshot":
		return cmd.add(f, a.Kind, nil)
	case "navigate_back", "navigate_home":
		cmd.cursor = cursor{}
		return cmd.add(f, a.Kind, nil)
	case "goto", "launch":
		cmd.cursor = cursor{}
		return cmd.add(f, "launch", obj{"url": a.URL})
	case "open_app":
		cmd.cursor = cursor{}
		return cmd.add(f, "open_app", obj{"app": a.App})
	case "select_option":
		if a.Index == nil {
			return errors.New("missing selection index")
		}
		return cmd.add(f, a.Kind, obj{"index": *a.Index})
	case "copy":
		return cmd.add(f, a.Kind, obj{"text": a.Text})
	case "take_note":
		if len(a.Text) > 4096 {
			return errors.New("note too long")
		}
		cmd.notes = append(cmd.notes, a.Text)
		return cmd.add(f, "screenshot", nil)
	}
	return errors.New("unsupported operation")
}

// Equivalent compares executed operations, ignoring decoder-specific raw_args.
// A near-repeat click counts as a possible stall within 2.5% of the viewport.
func Equivalent(a, b Plan) bool {
	if len(a.Actions) == 1 && len(b.Actions) == 1 {
		x, y := a.Actions[0], b.Actions[0]
		if x.Kind == y.Kind && strings.HasSuffix(x.Kind, "click") && x.Point != nil && y.Point != nil {
			return x.Button == y.Button && distance(*x.Point, *y.Point) <= .025
		}
	}
	return slices.EqualFunc(a.Actions, b.Actions, func(x, y Action) bool {
		x.RawArgs, y.RawArgs = nil, nil
		x.Repeat, y.Repeat = max(1, x.Repeat), max(1, y.Repeat)
		left, _ := json.Marshal(x)
		right, _ := json.Marshal(y)
		return string(left) == string(right)
	})
}

func distance(a, b Point) float64 { return max(a[0]-b[0], b[0]-a[0], a[1]-b[1], b[1]-a[1]) }
