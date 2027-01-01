// Package skycua implements the SkyCUA v1 inference contract. A Policy proposes
// normalized operations. Only an explicitly authorized AnewHand session executes them.
package skycua

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"slices"
	"strings"
	"unicode/utf8"
)

type Mode string

const (
	Dual             Mode = "skycua_dual"
	Fast             Mode = "skycua_fast"
	Native           Mode = "native_think"
	Direct           Mode = "native_no_think"
	Coordinates           = "normalized_0_1"
	MaxHistoryImages      = 9
	MaxPixels             = 1 << 24
	MaxBody               = 96 << 20
)

func ParseMode(s string) (Mode, error) {
	switch s {
	case "", "dual", string(Dual):
		return Dual, nil
	case "fast", string(Fast):
		return Fast, nil
	case "native", string(Native):
		return Native, nil
	case "direct", string(Direct):
		return Direct, nil
	}
	return "", fmt.Errorf("skycua: invalid mode %q", s)
}

// Image carries encoded bytes without paths. A raw RGB buffer can have row padding.
type Image struct {
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	Encoding    string `json:"encoding"`
	Channels    int    `json:"channels,omitempty"`
	DType       string `json:"dtype,omitempty"`
	Stride      int    `json:"stride,omitempty"`
	PixelSHA256 string `json:"pixel_sha256,omitempty"`
	Data        []byte `json:"data,omitempty"`
	Part        string `json:"image,omitempty"`
}

func Encoded(b []byte) (Image, error) {
	c, kind, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil || kind != "jpeg" && kind != "png" {
		return Image{}, errors.New("skycua: expected a PNG or JPEG image")
	}
	f := Image{Width: c.Width, Height: c.Height, Encoding: kind, Data: b}
	return f, f.validate()
}
func (f Image) validate() error {
	if f.Width <= 0 || f.Height <= 0 || f.Width > MaxPixels/f.Height || (f.Channels != 0 && f.Channels != 3) || (f.DType != "" && f.DType != "uint8") || len(f.Data) == 0 || f.Part != "" {
		return errors.New("skycua: expected uint8 RGB, up to 16 megapixels")
	}
	if f.Encoding == "rgb" {
		stride := f.Stride
		if stride == 0 {
			stride = f.Width * 3
		}
		if stride < 3*f.Width || stride > MaxBody/f.Height || len(f.Data) != stride*f.Height {
			return errors.New("skycua: invalid RGB stride or length")
		}
		return nil
	}
	c, kind, err := image.DecodeConfig(bytes.NewReader(f.Data))
	if err != nil || kind != f.Encoding || (kind != "jpeg" && kind != "png") || c.Width != f.Width || c.Height != f.Height || f.Stride != 0 {
		return errors.New("skycua: encoded image and metadata disagree")
	}
	return nil
}

// Point is normalized across the complete viewport, inclusive of both edges.
type Point [2]float64

func (p *Point) UnmarshalJSON(b []byte) error {
	var v []*float64
	if err := json.Unmarshal(b, &v); err != nil || len(v) != 2 || v[0] == nil || v[1] == nil {
		return errors.New("skycua: expected [x,y]")
	}
	*p = Point{*v[0], *v[1]}
	if !p.valid() {
		return errors.New("skycua: point outside [0,1]")
	}
	return nil
}
func (p Point) valid() bool { return p[0] >= 0 && p[0] <= 1 && p[1] >= 0 && p[1] <= 1 }

// Pixels follows the reference desktop floor and web nearest-pixel conventions.
func (p Point) Pixels(domain string, w, h int) (int, int, error) {
	if !p.valid() || w < 1 || h < 1 {
		return 0, 0, errors.New("skycua: invalid point or viewport")
	}
	scale := func(v float64, n int) int {
		z := v * float64(n)
		if domain != "desktop" {
			z = math.RoundToEven(z)
		}
		return min(n-1, int(z))
	}
	return scale(p[0], w), scale(p[1], h), nil
}

type Action struct {
	// Ref binds local clicks to a control observed by the host. It cannot be
	// supplied by a remote model or reused in later steps of a plan.
	Ref        int             `json:"-"`
	Kind       string          `json:"kind"`
	Point      *Point          `json:"point,omitempty"`
	EndPoint   *Point          `json:"end_point,omitempty"`
	Text       string          `json:"text,omitempty"`
	Key        string          `json:"key,omitempty"`
	Keys       []string        `json:"keys,omitempty"`
	Direction  string          `json:"direction,omitempty"`
	Amount     *int            `json:"amount,omitempty"`
	Repeat     int             `json:"repeat,omitempty"`
	DurationMS *int            `json:"duration_ms,omitempty"`
	Enter      bool            `json:"enter,omitempty"`
	Clear      bool            `json:"clear,omitempty"`
	Select     bool            `json:"select,omitempty"`
	App        string          `json:"app,omitempty"`
	URL        string          `json:"url,omitempty"`
	Index      *int            `json:"index,omitempty"`
	Button     string          `json:"button,omitempty"`
	RawArgs    json.RawMessage `json:"raw_args,omitempty"`
}

func (a *Action) UnmarshalJSON(data []byte) error {
	// v1 defaults an absent repeat to one. Explicit zero or null must
	// never turn into an unintended click.
	type fields Action
	var action fields
	decoded := struct {
		*fields
		Repeat *int `json:"repeat"`
	}{&action, new(1)}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&decoded); err != nil {
		return err
	}
	if decoded.Repeat == nil || *decoded.Repeat < 1 || *decoded.Repeat > 128 {
		return errors.New("skycua: repeat outside 1..128")
	}
	action.Repeat = *decoded.Repeat
	*a = Action(action)
	return nil
}

type Plan struct {
	Actions  []Action `json:"actions"`
	Terminal string   `json:"terminal,omitempty"`
	Message  string   `json:"terminal_message,omitempty"`
	RawText  string   `json:"raw_text,omitempty"`
	Protocol string   `json:"coordinate_protocol,omitempty"`
}

type HistoryItem struct {
	Step           int    `json:"step"`
	Accepted       string `json:"accepted_route"`
	Plan           Plan   `json:"plan"`
	Feedback       string `json:"feedback,omitempty"`
	NativeResponse string `json:"native_response,omitempty"`
	FrameRef       string `json:"frame_ref,omitempty"`
}
type Routing struct {
	Escalations int  `json:"escalations_used"`
	Sticky      int  `json:"sticky_remaining"`
	Stall       bool `json:"stall_detected"`
	StallCount  int  `json:"stall_count"`
	RepeatCount int  `json:"repeat_action_count"`
	SameFrames  int  `json:"same_frame_count"`
	Verify      bool `json:"verify_before_finish"`
	MaxSlow     int  `json:"max_slow_steps_per_ep,omitempty"`
}

type Request struct {
	// View is available only to in-process policies, never sent over HTTP.
	View         View           `json:"-"`
	Version      int            `json:"version"`
	ID           string         `json:"request_id"`
	Episode      string         `json:"episode_id"`
	Task         string         `json:"task"`
	Domain       string         `json:"domain"`
	Mode         Mode           `json:"mode"`
	Step         int            `json:"step"`
	Observation  Image          `json:"observation"`
	History      []HistoryItem  `json:"history,omitempty"`
	Frames       []Image        `json:"history_frames,omitempty"`
	Context      map[string]any `json:"context,omitempty"`
	Routing      Routing        `json:"routing"`
	Capabilities []string       `json:"capabilities"`
	Profile      string         `json:"profile,omitempty"`
	MaxNewTokens int            `json:"max_new_tokens,omitempty"`
	ReturnIDs    bool           `json:"return_token_ids,omitempty"`
}
type Route struct {
	Attempted   []string `json:"attempted"`
	Accepted    string   `json:"accepted"`
	Reason      string   `json:"reason"`
	Fallback    bool     `json:"fallback"`
	Entropy     *float64 `json:"entropy,omitempty"`
	Uncertainty *float64 `json:"uncertainty,omitempty"`
}
type Result struct {
	Version      int                 `json:"version"`
	ID           string              `json:"request_id"`
	Status       string              `json:"status"`
	Plan         Plan                `json:"plan"`
	Route        Route               `json:"route"`
	Usage        map[string]*int     `json:"usage,omitempty"`
	Timing       map[string]*float64 `json:"timing_ms,omitempty"`
	Profile      string              `json:"profile_id,omitempty"`
	Failure      string              `json:"failure_kind,omitempty"`
	ErrorMessage string              `json:"error_message,omitempty"`
	FinishReason string              `json:"finish_reason,omitempty"`
	RawOutput    string              `json:"raw_model_output,omitempty"`
	GeneratedIDs []int               `json:"generated_ids,omitempty"`
	Metadata     map[string]any      `json:"metadata,omitempty"`
}

// Policy implementations may be in-process or remote. They never dispatch events.
type Policy interface {
	Act(context.Context, Request) (Result, error)
}
type PolicyFunc func(context.Context, Request) (Result, error)

func (p PolicyFunc) Act(ctx context.Context, r Request) (Result, error) { return p(ctx, r) }

func newID() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
func NewRequest(task, domain string, mode Mode, frame Image) Request {
	return Request{Version: 1, ID: newID(), Episode: newID(), Task: task, Domain: domain, Mode: mode, Observation: frame,
		Profile: "default", Context: map[string]any{"slow_plan_handoff": true, "preserve_thinking": false},
		Routing: Routing{Verify: mode == Dual}}
}

func (q Request) Validate() error {
	if q.Version != 1 || strings.TrimSpace(q.Task) == "" || q.Step < 0 || q.MaxNewTokens < 0 || q.MaxNewTokens > 16384 || !slices.Contains([]string{"browser", "desktop", "mobile", "grounding"}, q.Domain) {
		return errors.New("skycua: invalid v1 task, domain, step or token budget")
	}
	if m, err := ParseMode(string(q.Mode)); err != nil || m != q.Mode {
		return errors.New("skycua: invalid inference mode")
	}
	s := q.Routing
	if min(s.Escalations, s.Sticky, s.StallCount, s.RepeatCount, s.SameFrames, s.MaxSlow) < 0 || s.MaxSlow > 0 && (q.Mode == Direct || q.Mode == Native) {
		return errors.New("skycua: invalid routing counters or slow budget")
	}
	if len(q.Frames) > MaxHistoryImages || len(q.Frames) > len(q.History) {
		return errors.New("skycua: expected at most nine history frames aligned to past turns")
	}
	for _, h := range q.History {
		if h.Step < 0 || (h.Accepted != "native" && h.Accepted != "fast") || h.Plan.validate() != nil {
			return errors.New("skycua: invalid history item")
		}
	}
	if err := q.Observation.validate(); err != nil {
		return err
	}
	total := len(q.Observation.Data)
	for _, f := range q.Frames {
		if err := f.validate(); err != nil {
			return err
		}
		total += len(f.Data)
	}
	if total > MaxBody {
		return errors.New("skycua: images exceed 96 MiB request limit")
	}
	return nil
}

func (p Plan) validate() error {
	if p.Protocol != "" && p.Protocol != Coordinates {
		return errors.New("skycua: unsupported coordinate protocol")
	}
	if len(p.Actions) == 0 && p.Terminal == "" || len(p.Actions) > 128 {
		return errors.New("skycua: empty or oversized action plan")
	}
	if !slices.Contains([]string{"", "finished", "infeasible", "needs_user", "grounding_refusal"}, p.Terminal) {
		return errors.New("skycua: unknown terminal")
	}
	count := 0
	for i, a := range p.Actions {
		count += max(1, a.Repeat)
		if a.Kind == "" || a.Repeat < 0 || a.Repeat > 128 || count > 128 || (a.Point != nil && !a.Point.valid()) || (a.EndPoint != nil && !a.EndPoint.valid()) {
			return errors.New("skycua: invalid action or coordinates")
		}
		if a.Ref != 0 && (i != 0 || a.Ref < 1 || a.Repeat > 1 || a.Kind != "click" || a.Point != nil || a.Button != "") {
			return errors.New("skycua: invalid local control reference")
		}
		if err := a.validateFields(); err != nil {
			return err
		}
	}
	return nil
}

func (a Action) validateFields() error {
	// Do not silently discard a non-default argument. A malformed later
	// action must reject the entire plan, including any valid prefix.
	pointer, button, keyboard, scroll, text, duration := false, false, false, false, false, false
	switch a.Kind {
	case "click", "double_click", "triple_click", "middle_click", "right_click", "mouse_down", "mouse_up":
		pointer, button = true, true
	case "long_press", "drag", "swipe":
		pointer, button, duration = true, true, true
		scroll = a.Kind == "swipe" && a.EndPoint == nil
		if a.Kind == "drag" && a.EndPoint == nil {
			return errors.New("skycua: missing drag end point")
		}
	case "hover":
		pointer = true
		if a.Point == nil {
			return errors.New("skycua: missing hover point")
		}
	case "scroll":
		pointer, scroll = true, true
	case "type":
		pointer, text = true, true
	case "copy", "take_note":
		text = true
	case "key", "hotkey", "key_down", "key_up":
		keyboard = true
		if (a.Key == "") == (len(a.Keys) == 0) || len(a.Keys) > 8 {
			return errors.New("skycua: invalid key arguments")
		}
	case "wait":
		duration = true
	case "screenshot", "get_url", "navigate_back", "navigate_home", "goto", "launch", "open_app", "select_option":
	default:
		return errors.New("skycua: unknown plan operation")
	}
	if !pointer && a.Point != nil || a.EndPoint != nil && a.Kind != "swipe" && a.Kind != "drag" {
		return errors.New("skycua: unexpected pointer coordinates")
	}
	if a.Button != "" && (!button || !slices.Contains([]string{"left", "right", "middle"}, a.Button) ||
		a.Kind == "right_click" && a.Button != "right" || a.Kind == "middle_click" && a.Button != "middle") {
		return errors.New("skycua: invalid or conflicting mouse button")
	}
	if scroll && !slices.Contains([]string{"up", "down", "left", "right"}, a.Direction) || !scroll && (a.Direction != "" || a.Amount != nil) || a.Amount != nil && (*a.Amount < 0 || *a.Amount > 4096) {
		return errors.New("skycua: invalid scroll arguments")
	}
	if !keyboard && (a.Key != "" || len(a.Keys) > 0) || !text && a.Text != "" || a.Kind != "type" && (a.Enter || a.Clear || a.Select) || len(a.Text) > 64<<10 || strings.ContainsRune(a.Text, 0) || !utf8.ValidString(a.Text) {
		return errors.New("skycua: invalid keyboard or text arguments")
	}
	if a.DurationMS != nil && (!duration || *a.DurationMS < 0 || *a.DurationMS > 10000) {
		return errors.New("skycua: invalid duration")
	}
	if (a.URL != "") != (a.Kind == "goto" || a.Kind == "launch") || (a.App != "") != (a.Kind == "open_app") ||
		(a.Index != nil) != (a.Kind == "select_option") || a.Index != nil && (*a.Index < 0 || *a.Index > 9999) {
		return errors.New("skycua: invalid navigation or selection arguments")
	}
	return nil
}

func (r Result) check(q Request) error {
	if r.Version != 1 || r.ID != q.ID {
		return errors.New("skycua: mismatched version or request id")
	}
	if r.Status != "ok" {
		return fmt.Errorf("skycua: prediction failed (%q)", r.Failure)
	}
	if r.Route.Accepted != "fast" && r.Route.Accepted != "native" || !slices.Contains(r.Route.Attempted, r.Route.Accepted) {
		return errors.New("skycua: invalid route")
	}
	native := slices.Contains(r.Route.Attempted, "native")
	fast := slices.Contains(r.Route.Attempted, "fast")
	if q.Mode == Fast && native || (q.Mode == Native || q.Mode == Direct) && fast || len(r.Route.Attempted) > 3 {
		return errors.New("skycua: route conflicts with mode")
	}
	for i, attempt := range r.Route.Attempted {
		if attempt != "native" && (attempt != "fast" || i != 0) {
			return errors.New("skycua: invalid route attempts")
		}
	}
	if native && q.Routing.MaxSlow > 0 {
		left := q.Routing.MaxSlow - q.Routing.Escalations
		if left <= 0 || left == 1 && q.Routing.Verify && r.Route.Reason != "verify_finish" {
			return errors.New("skycua: slow budget exhausted or reserved for verification")
		}
	}
	if r.Route.Fallback != (r.Route.Accepted == "fast" && native) || r.Route.Fallback && (q.Domain == "grounding" || r.Route.Reason == "verify_finish" || !outputFailure(r)) || r.Failure != "" && !r.Route.Fallback {
		return errors.New("skycua: unhandled inference failure")
	}
	for _, prefix := range []string{"length", "truncated", "max_tokens", "unclosed_at_", "eos_unclosed", "abort", "error", "fail", "cancel", "invalid_model_output", "unsupported_action", "timeout", "model_error", "server_error", "infra_error", "execution_error", "environment_error"} {
		if strings.HasPrefix(r.FinishReason, prefix) {
			return errors.New("skycua: incomplete model output")
		}
	}
	if err := r.Plan.validate(); err != nil {
		return err
	}
	if r.Route.Accepted == "fast" && (len(r.Plan.Actions) > 1 || r.Plan.Terminal != "" && len(r.Plan.Actions) != 0) {
		return errors.New("skycua: fast proposals must have exactly one action or terminal")
	}
	if q.Domain == "grounding" {
		if r.Plan.Terminal == "grounding_refusal" && len(r.Plan.Actions) == 0 {
			return nil
		}
		if r.Plan.Terminal != "" || len(r.Plan.Actions) != 1 || r.Plan.Actions[0].Kind != "click" || r.Plan.Actions[0].Point == nil || r.Plan.Actions[0].Repeat > 1 {
			return errors.New("skycua: grounding requires a single point or refusal")
		}
	} else if r.Plan.Terminal == "grounding_refusal" {
		return errors.New("skycua: unexpected grounding refusal")
	}
	if q.Mode == Dual && q.Routing.Verify && r.Plan.Terminal == "finished" && r.Route.Accepted != "native" {
		return errors.New("skycua: refused unverified fast finish")
	}
	for _, a := range r.Plan.Actions {
		if q.Capabilities != nil && !slices.Contains(q.Capabilities, a.Kind) {
			return fmt.Errorf("skycua: executor did not grant %q", a.Kind)
		}
	}
	return nil
}
