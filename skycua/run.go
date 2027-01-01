package skycua

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/anewverse/anewhand"
	"github.com/anewverse/anewhand/internal/planning"
)

// RunOptions is for an interactive, host-selected browser, desktop or mobile
// web session. Choosing a remote Policy explicitly shares visual observations.
type RunOptions struct {
	Domain        string
	Mode          Mode
	MaxSteps      int
	MaxOperations int
	MaxSlow       int
	MaxNewTokens  int
	// StickySteps prefers the slow policy for this many additional turns
	// after an escalation. A sticky turn never extends the window.
	StickySteps int
	// FrameLimit defaults to nine previous frames. Set -1 for current only.
	FrameLimit int
	// Platform can further specialize requests, e.g. "game".
	Platform string
	Context  map[string]any
	Goals    <-chan string
	Check    func(anewhand.Frame) bool
	OnTurn   func(Turn)
	// Stop when the host condition passes, without another inference request.
	StopOnCheck bool
	// VerifyWait allows an asynchronous application receipt to appear
	// after a finished decision. Only observations are retried.
	VerifyWait time.Duration
}

type Turn struct {
	Step        int      `json:"step"`
	Route       Route    `json:"route"`
	Actions     []string `json:"actions"`
	Terminal    string   `json:"terminal,omitempty"`
	PolicyMS    float64  `json:"policy_ms"`
	ModelMS     *float64 `json:"model_ms,omitempty"`
	ExecutionMS float64  `json:"execution_ms"`
	Stall       bool     `json:"stall"`
	SameFrame   bool     `json:"same_frame"`
	Operations  int      `json:"operations"`
	Interrupted bool     `json:"interrupted,omitempty"`
}
type Report struct {
	Terminal   string         `json:"terminal"`
	Answer     string         `json:"answer,omitempty"`
	Verified   bool           `json:"verified"`
	Steps      int            `json:"steps"`
	SlowTurns  int            `json:"slow_turns"`
	Operations int            `json:"operations"`
	ElapsedMS  float64        `json:"elapsed_ms"`
	View       anewhand.Frame `json:"view"`
}

var (
	ErrUnverified = errors.New("skycua: final observation failed host check")
	ErrSteps      = errors.New("skycua: decision budget exhausted")
	ErrOperations = errors.New("skycua: operation budget exhausted")
)

type episode struct {
	id                 string
	history            []HistoryItem
	frames             []Image
	previous           Image
	notes              []string
	same, slow, sticky int
	cursor             cursor
}

func (e *episode) routing(same bool, maxSlow int) Routing {
	if same && len(e.history) > 0 && e.history[len(e.history)-1].Accepted == "fast" {
		e.same++
	} else {
		e.same = 0
	}
	var recent []Plan
	for _, h := range slices.Backward(e.history) {
		if h.Accepted != "fast" {
			break
		}
		recent = append(recent, h.Plan)
	}
	repeats := 0
	for i := 1; i < len(recent) && Equivalent(recent[i-1], recent[i]); i++ {
		repeats++
	}
	if len(recent) >= 4 && Equivalent(recent[0], recent[2]) && Equivalent(recent[1], recent[3]) {
		repeats = max(1, repeats)
	}
	count := max(e.same, repeats)
	return Routing{Escalations: e.slow, Sticky: e.sticky, MaxSlow: maxSlow, Verify: true, SameFrames: e.same, RepeatCount: repeats, Stall: count > 0, StallCount: count}
}

func (e *episode) request(task string, f anewhand.Frame, o RunOptions, caps []string) (Request, bool, error) {
	img, err := Encoded(f.JPEG)
	if err != nil || img.Width != f.Width || img.Height != f.Height {
		return Request{}, false, errors.New("skycua: session needs a screenshot matching viewport dimensions")
	}
	same := bytes.Equal(e.previous.Data, img.Data)
	q := NewRequest(task, o.Domain, o.Mode, img)
	q.View = View{Text: f.Text, Elements: slices.Clone(f.Elements), Feedback: f.Feedback}
	q.Episode, q.Step, q.Capabilities, q.MaxNewTokens = e.id, len(e.history), caps, o.MaxNewTokens
	q.History, q.Frames = e.history, e.frames
	for k, v := range o.Context {
		q.Context[k] = v
	}
	q.Context["screen_unchanged"] = same
	if _, ok := q.Context["fast_system_prompt_variant"]; !ok {
		q.Context["fast_system_prompt_variant"] = "compact"
	}
	if _, ok := q.Context["native_system_prompt_variant"]; !ok {
		q.Context["native_system_prompt_variant"] = "full"
	}
	if _, ok := q.Context["visual_profile"]; !ok {
		q.Context["visual_profile"] = map[string]int{"max_images": 10, "min_pixels": 65536, "max_pixels": 2073600, "history_max_pixels": 589824, "far_history_max_pixels": 131072, "recent_history_frames": 1}
	}
	if len(e.notes) > 0 {
		q.Context["notes"] = slices.Clone(e.notes)
	}
	if f.Feedback != "" {
		q.Context["feedback"] = f.Feedback
	}
	if o.Platform != "" {
		q.Context["platform"] = o.Platform
	}
	if o.Mode == Dual {
		q.Routing = e.routing(same, o.MaxSlow)
	}
	return q, same, q.Validate()
}

func (e *episode) record(q Request, r Result, cmd commands, feedback string, limit int) {
	// History is committed only after the entire input turn was observed.
	h := HistoryItem{Step: q.Step, Accepted: r.Route.Accepted, Plan: r.Plan, Feedback: feedback}
	// A local control reference expires after dispatch. Store the normalized
	// location for future visual turns, including a remote slow policy.
	h.Plan.Actions = slices.Clone(h.Plan.Actions)
	for i, a := range h.Plan.Actions {
		if a.Ref > 0 {
			el := q.View.Elements[a.Ref-1]
			h.Plan.Actions[i].Point = pixelPoint(el.X, el.Y, q)
			h.Plan.Actions[i].Ref = 0
		}
	}
	if h.Accepted == "native" {
		h.NativeResponse = r.Plan.RawText
	}
	e.history = append(e.history, h)
	e.previous = q.Observation
	if limit > 0 {
		if len(e.frames) == limit {
			e.frames = slices.Delete(e.frames, 0, 1)
		}
		e.frames = append(e.frames, q.Observation)
	}
	e.notes = append(e.notes, cmd.notes...)
	if len(e.notes) > 32 {
		e.notes = slices.Clone(e.notes[len(e.notes)-32:])
	}
	e.cursor = cmd.cursor
}

// Run sends only confirmed turns back to the policy. Timings and action names
// are observable without logging images, typed text, model internals or notes.
func Run(ctx context.Context, s *anewhand.Session, task string, p Policy, o RunOptions) (report Report, err error) {
	if s == nil || p == nil || strings.TrimSpace(task) == "" {
		return report, errors.New("skycua: session, task and policy required")
	}
	if o.Domain == "" {
		o.Domain = "browser"
	}
	if o.Domain == "grounding" {
		return report, errors.New("skycua: use Predict for grounding without execution")
	}
	if o.Mode == "" {
		o.Mode = Dual
	}
	if o.MaxSteps == 0 {
		o.MaxSteps = 32
	}
	if o.MaxOperations == 0 {
		o.MaxOperations = 4 * o.MaxSteps
	}
	if o.FrameLimit == 0 {
		o.FrameLimit = MaxHistoryImages
	}
	if o.MaxSteps < 1 || o.MaxOperations < 1 || o.FrameLimit < -1 || o.FrameLimit > MaxHistoryImages || o.MaxSlow < 0 || o.StickySteps < 0 || (o.MaxSlow != 0 || o.StickySteps != 0) && o.Mode != Dual || (o.StopOnCheck || o.VerifyWait > 0) && o.Check == nil || o.VerifyWait < 0 {
		return report, errors.New("skycua: invalid run limits or completion check")
	}
	start := time.Now()
	defer func() {
		report.ElapsedMS = ms(time.Since(start))
		if release := s.ReleaseInputs(); release != nil {
			err = errors.Join(err, release)
		}
	}()
	caps := Capabilities(s)
	ep := episode{id: newID()}
	reset := func(updated string) error {
		if err := s.ReleaseInputs(); err != nil {
			return err
		}
		task = updated
		ep = episode{id: newID()}
		report.Terminal, report.Answer, report.Verified = "", "", false
		view, err := s.Observe(ctx)
		report.View = view
		return err
	}
	report.View, err = s.Observe(ctx)
	for err == nil {
		if o.StopOnCheck && o.Check(report.View) {
			report.Verified = true
			report.Terminal = "finished"
			return report, nil
		}
		if report.Steps >= o.MaxSteps {
			return report, ErrSteps
		}
		q, same, buildErr := ep.request(task, report.View, o, caps)
		if buildErr != nil {
			return report, buildErr
		}
		t := time.Now()
		result, updated, planErr := planning.Next(ctx, o.Goals, func(c context.Context) (Result, error) { return p.Act(c, q) })
		if planErr != nil {
			return report, planErr
		}
		if updated != "" {
			err = reset(updated)
			continue
		}
		if err := ctx.Err(); err != nil {
			return report, err
		}
		if err := result.check(q); err != nil {
			return report, err
		}
		report.Steps++
		if slices.Contains(result.Route.Attempted, "native") {
			ep.slow++
			report.SlowTurns++
		}
		if ep.sticky > 0 {
			ep.sticky--
		} else if o.Mode == Dual && result.Route.Accepted == "native" {
			ep.sticky = o.StickySteps
		}
		if o.MaxSlow > 0 && ep.slow > o.MaxSlow {
			return report, errors.New("skycua: server exceeded slow budget")
		}
		turn := Turn{Step: report.Steps, Route: result.Route, Terminal: result.Plan.Terminal, PolicyMS: ms(time.Since(t)), ModelMS: result.Timing["model_total"], SameFrame: same, Stall: q.Routing.Stall}
		for _, a := range result.Plan.Actions {
			turn.Actions = append(turn.Actions, a.Kind)
		}
		cmd, compileErr := compile(result.Plan, report.View, o.Domain, ep.cursor)
		if compileErr != nil {
			return report, compileErr
		}
		if len(cmd.raw) > o.MaxOperations-report.Operations {
			return report, ErrOperations
		}
		if len(cmd.raw) > 0 {
			t = time.Now()
			fresh, dispatchErr := s.SequenceUntil(ctx, report.View.FrameID, cmd.raw, func() bool {
				updated = planning.Pending(o.Goals)
				return updated != ""
			})
			turn.ExecutionMS = ms(time.Since(t))
			if dispatchErr != nil {
				var partial *anewhand.SequenceError
				if errors.As(dispatchErr, &partial) {
					turn.Operations = partial.Completed
					report.Operations += partial.Completed
				}
				if fresh.FrameID != "" {
					report.View = fresh
				}
				if updated != "" && errors.Is(dispatchErr, anewhand.ErrInterrupted) && !errors.Is(dispatchErr, anewhand.ErrUncertain) {
					turn.Interrupted = true
					turn.Terminal = ""
					if o.OnTurn != nil {
						o.OnTurn(turn)
					}
					err = reset(updated)
					continue
				}
				return report, dispatchErr
			}
			report.View = fresh
			turn.Operations = len(cmd.raw)
			report.Operations += turn.Operations
			ep.record(q, result, cmd, fresh.Feedback, o.FrameLimit)
		}
		if o.OnTurn != nil {
			o.OnTurn(turn)
		}
		if updated = planning.Pending(o.Goals); updated != "" {
			err = reset(updated)
			continue
		}
		if result.Plan.Terminal != "" {
			report.Terminal, report.Answer = result.Plan.Terminal, result.Plan.Message
			if report.Terminal == "finished" && o.Check != nil {
				report.Verified = o.Check(report.View)
				if !report.Verified && o.VerifyWait > 0 {
					updated, err = report.waitForCheck(ctx, s, o)
					if err != nil {
						return report, err
					}
					if updated != "" {
						err = reset(updated)
						continue
					}
				}
				if !report.Verified {
					return report, ErrUnverified
				}
			}
			return report, nil
		}
	}
	return report, err
}

func (r *Report) waitForCheck(ctx context.Context, s *anewhand.Session, o RunOptions) (string, error) {
	deadline, stop := context.WithTimeout(ctx, o.VerifyWait)
	defer stop()
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for !r.Verified {
		if r.Operations >= o.MaxOperations {
			return "", ErrOperations
		}
		select {
		case goal, ok := <-o.Goals:
			if !ok {
				o.Goals = nil
				continue
			}
			if strings.TrimSpace(goal) != "" {
				return goal, nil
			}
		case <-deadline.Done():
			if err := ctx.Err(); err != nil {
				return "", err
			}
			return "", ErrUnverified
		case <-ticker.C:
			view, err := s.Observe(deadline)
			if err != nil {
				if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
					return "", ErrUnverified
				}
				return "", err
			}
			r.Operations++
			r.View = view
			r.Verified = o.Check(view)
		}
	}
	return "", nil
}

// Prediction is safe to print. Retain native raw output only in the
// in-memory Request history needed by the next turn.
type Prediction struct {
	Actions  []Action            `json:"actions"`
	Terminal string              `json:"terminal,omitempty"`
	Message  string              `json:"message,omitempty"`
	Route    Route               `json:"route"`
	Timing   map[string]*float64 `json:"timing_ms,omitempty"`
	Pixel    *[2]int             `json:"pixel,omitempty"`
}

func Predict(ctx context.Context, p Policy, q Request) (Prediction, error) {
	if p == nil {
		return Prediction{}, fmt.Errorf("skycua: policy required")
	}
	if err := q.Validate(); err != nil {
		return Prediction{}, err
	}
	r, err := p.Act(ctx, q)
	if err != nil {
		return Prediction{}, err
	}
	if err := r.check(q); err != nil {
		return Prediction{}, err
	}
	out := Prediction{Actions: slices.Clone(r.Plan.Actions), Terminal: r.Plan.Terminal, Message: r.Plan.Message, Route: r.Route, Timing: r.Timing}
	for i := range out.Actions {
		out.Actions[i].RawArgs = nil
	}
	if len(out.Actions) == 1 && out.Actions[0].Point != nil {
		x, y, err := out.Actions[0].Point.Pixels(q.Domain, q.Observation.Width, q.Observation.Height)
		if err != nil {
			return Prediction{}, err
		}
		out.Pixel = &[2]int{x, y}
	}
	return out, nil
}
