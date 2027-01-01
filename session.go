// Package anewhand exposes one host-selected viewport to an application or agent.
// A session owns its driver and should be closed at the end of a conversation.
package anewhand

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"
)

const ToolName = "computer_use"

type Element struct {
	Ref      int    `json:"ref"`
	Role     string `json:"role"`
	Name     string `json:"name"`
	X        int    `json:"x"`
	Y        int    `json:"y"`
	Focused  bool   `json:"focused,omitempty"`
	Disabled bool   `json:"disabled,omitempty"`
	Checked  *bool  `json:"checked,omitempty"`
}

// SameControl checks a previously observed, one-based ref against a new
// control list before dispatching a coordinate event.
func SameControl(previous, current []Element, ref int) bool {
	if ref < 1 || ref > len(previous) || ref > len(current) {
		return false
	}
	old, now := previous[ref-1], current[ref-1]
	sameState := old.Checked == nil && now.Checked == nil ||
		old.Checked != nil && now.Checked != nil && *old.Checked == *now.Checked
	return sameState && old.Name == now.Name && old.Role == now.Role && old.X == now.X && old.Y == now.Y && !now.Disabled
}

// SameFocus compares the focused controls. When neither is known, callers
// must decide whether a missing focus is acceptable for the requested action.
func SameFocus(previous, current []Element, required bool) bool {
	focus := func(el Element) bool { return el.Focused }
	i, j := slices.IndexFunc(previous, focus), slices.IndexFunc(current, focus)
	if i < 0 || j < 0 {
		return !required && i == j
	}
	return i == j && SameControl(previous, current, i+1)
}

// Frame uses viewport-relative pixels at scale 1. JPEG never enters JSON.
type Frame struct {
	FrameID   string    `json:"frame"`
	Width     int       `json:"width"`
	Height    int       `json:"height"`
	Text      string    `json:"text"`
	Elements  []Element `json:"elements,omitempty"`
	Truncated bool      `json:"truncated,omitempty"`
	JPEG      []byte    `json:"-"`
}

// Driver performs one operation and observes its result. Implementations
// must check the target and honor cancellation. Calls are serialized.
type Driver interface {
	Size() (width, height int)
	Perform(context.Context, Action) (Frame, error)
	Close() error
}

type Options struct {
	AllowInput bool
	MaxActions int // Includes screenshots. Defaults to 32 per session.
	// Authorize runs with resolved coordinates before every driver call.
	// Required for desktop sessions. Callbacks must not reenter the session.
	Authorize func(context.Context, Action) error
}

type Session struct {
	driver        Driver
	opts          Options
	width, height int
	life          context.Context
	cancel        context.CancelFunc
	gate          chan struct{}
	once          sync.Once
	closeErr      error
	attempts      int
	uncertain     bool
	latest        Frame
}

var (
	ErrUncertain     = errors.New("computer_use: input may have been delivered, verify the result manually and reopen the session")
	ErrClosed        = errors.New("computer_use: session closed")
	ErrLimit         = errors.New("computer_use: action budget exhausted")
	ErrStale         = errors.New("computer_use: missing or stale frame, take a new screenshot")
	ErrReadOnly      = errors.New("computer_use: input is disabled")
	ErrUnsupported   = errors.New("computer_use: desktop requires macOS 14.2+ and cgo")
	ErrAuthorization = errors.New("computer_use: desktop requires a bundle ID and authorization callback")
)

type Permissions struct {
	Supported, ScreenRecording, Accessibility bool
	Frontmost                                 string
}

// OpenDesktop binds a single already-focused window. Access must already
// be granted by the OS. The driver never launches or activates an app.
func OpenDesktop(bundleID string, opts Options) (*Session, error) {
	if bundleID == "" || opts.Authorize == nil {
		return nil, ErrAuthorization
	}
	d, err := openDesktop(bundleID)
	if err != nil {
		return nil, err
	}
	s, err := New(d, opts)
	if err != nil {
		_ = d.Close()
	}
	return s, err
}

// New takes ownership of d on success.
func New(d Driver, opts Options) (*Session, error) {
	if d == nil || opts.MaxActions < 0 {
		return nil, errors.New("computer_use: invalid driver or budget")
	}
	w, h := d.Size()
	if w <= 0 || h <= 0 {
		return nil, errors.New("computer_use: invalid viewport")
	}
	if opts.MaxActions == 0 {
		opts.MaxActions = 32
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Session{driver: d, opts: opts, width: w, height: h, life: ctx, cancel: cancel, gate: make(chan struct{}, 1)}, nil
}

func (s *Session) Close() error {
	s.once.Do(func() {
		s.cancel()
		s.gate <- struct{}{}
		defer func() { <-s.gate }()
		s.latest = Frame{}
		s.closeErr = s.driver.Close()
	})
	return s.closeErr
}

func (s *Session) lock(ctx context.Context) error {
	select {
	case <-s.life.Done():
		return ErrClosed
	case <-ctx.Done():
		return ctx.Err()
	case s.gate <- struct{}{}:
		if s.life.Err() != nil {
			<-s.gate
			return ErrClosed
		}
		return nil
	}
}

func (s *Session) perform(ctx context.Context, a Action) (Frame, error) {
	if err := s.lock(ctx); err != nil {
		return Frame{}, err
	}
	defer func() { <-s.gate }()
	if s.uncertain {
		return Frame{}, ErrUncertain
	}
	if s.attempts >= s.opts.MaxActions {
		return Frame{}, ErrLimit
	}
	if a.Action != "screenshot" {
		if !s.opts.AllowInput {
			return Frame{}, ErrReadOnly
		}
		if a.Frame == "" || a.Frame != s.latest.FrameID {
			return Frame{}, ErrStale
		}
		if a.Ref != 0 {
			if a.Ref < 1 || a.Ref > len(s.latest.Elements) {
				return Frame{}, errors.New("computer_use: unknown element ref")
			}
			el := s.latest.Elements[a.Ref-1]
			if el.Disabled {
				return Frame{}, errors.New("computer_use: disabled element")
			}
			a.X, a.Y = el.X, el.Y
		}
	}
	// Consume the previous observation even if capture fails after input.
	s.latest = Frame{}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(s.life, cancel)
	defer stop()
	if s.opts.Authorize != nil {
		if err := s.opts.Authorize(ctx, a); err != nil {
			return Frame{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return Frame{}, err
	}
	s.attempts++
	f, err := s.driver.Perform(ctx, a)
	if errors.Is(err, ErrUncertain) {
		s.uncertain = true
	}
	if err != nil {
		return Frame{}, err
	}
	// A successful dispatch followed by a lost result must never be retried.
	failedResult := func(cause error) (Frame, error) {
		if a.Action != "screenshot" {
			s.uncertain = true
			cause = errors.Join(ErrUncertain, cause)
		}
		return Frame{}, cause
	}
	if err := ctx.Err(); err != nil {
		return failedResult(err)
	}
	var token [8]byte
	rand.Read(token[:])
	f.FrameID = hex.EncodeToString(token[:])
	f.Width, f.Height = s.width, s.height
	f.Elements = slices.Clone(f.Elements)
	for i, e := range f.Elements {
		if e.Checked != nil {
			f.Elements[i].Checked = new(*e.Checked)
		}
	}
	for i := range f.Elements {
		e := &f.Elements[i]
		if e.X < 0 || e.X >= s.width || e.Y < 0 || e.Y >= s.height {
			return failedResult(errors.New("computer_use: driver returned invalid control position"))
		}
		e.Ref = i + 1
	}
	// Keep the JSON result below 32 KiB for tool consumers.
	// Quoting and multi-byte labels can cost several times their rune count.
	for {
		b, _ := json.Marshal(f)
		if len(b) <= 31<<10 {
			break
		}
		f.Truncated = true
		if len(f.Text) > 12<<10 || len(f.Elements) == 0 {
			runes := []rune(f.Text)
			f.Text = string(runes[:len(runes)/2])
		} else {
			f.Elements = f.Elements[:len(f.Elements)*3/4]
		}
	}
	// Keep only the fields needed for future dispatch.
	s.latest = Frame{FrameID: f.FrameID, Elements: slices.Clone(f.Elements)}
	return f, nil
}

// Invoke validates a single JSON tool call. A frame token is consumed on
// authorization, including on denial. Each call has a 20 second deadline.
func (s *Session) Invoke(ctx context.Context, raw json.RawMessage) (Frame, error) {
	a, err := s.decode(raw)
	if err != nil {
		return Frame{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return s.perform(ctx, a)
}

func (s *Session) Observe(ctx context.Context) (Frame, error) {
	return s.Invoke(ctx, []byte(`{"action":"screenshot"}`))
}

// Click resolves an exact, unique name in the supplied frame. The session
// validates its token and resolves the actual coordinates from its own copy.
func (s *Session) Click(ctx context.Context, f Frame, name string) (Frame, error) {
	var ref int
	for _, el := range f.Elements {
		if name != "" && el.Name == name {
			if ref != 0 {
				return Frame{}, errors.New("computer_use: ambiguous control name")
			}
			ref = el.Ref
		}
	}
	if ref == 0 {
		return Frame{}, errors.New("computer_use: control not found")
	}
	raw, _ := json.Marshal(map[string]any{"action": "click", "ref": ref, "frame": f.FrameID})
	return s.Invoke(ctx, raw)
}

func (s *Session) Type(ctx context.Context, f Frame, text string) (Frame, error) {
	raw, _ := json.Marshal(map[string]string{"action": "type", "text": text, "frame": f.FrameID})
	return s.Invoke(ctx, raw)
}

// WaitFor polls using only fresh observations. Each poll consumes one
// action. Set a context deadline to bound the total wait.
func (s *Session) WaitFor(ctx context.Context, check func(Frame) bool) (Frame, error) {
	if check == nil {
		return Frame{}, errors.New("computer_use: missing wait condition")
	}
	for {
		f, err := s.Observe(ctx)
		if err != nil || check(f) {
			return f, err
		}
		select {
		case <-ctx.Done():
			return Frame{}, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}
