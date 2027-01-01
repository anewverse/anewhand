// Package agent connects an AnewHand session to a one-decision-at-a-time planner.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/anewverse/anewhand"
	"github.com/go-json-experiment/json/jsontext"
)

// Turn includes one observation. JPEG is nil unless explicitly enabled.
type Turn struct {
	Goal     string            `json:"goal"`
	Previous []json.RawMessage `json:"recent_actions,omitempty"`
	View     anewhand.Frame    `json:"view"`
	Tool     anewhand.Spec     `json:"tool"`
}

// Planner must honor context cancellation. Return one tool argument object,
// {"done":"answer"} or {"blocked":"reason"}. Never dispatch actions here.
type Planner func(context.Context, Turn) (json.RawMessage, error)

type Options struct {
	Vision bool
	// Goals replaces the current goal. An update cancels pending planning,
	// never a dispatched action. Closing the channel leaves the last goal active.
	Goals <-chan string
	// Check independently verifies a completion against the latest observation.
	Check func(anewhand.Frame) bool
}

type Result struct {
	Answer   string         `json:"answer"`
	Verified bool           `json:"verified"`
	View     anewhand.Frame `json:"view"`
}

var ErrUnverified = errors.New("anewhand: completion did not pass the host check")

// Run observes before planning and after each action. The session's budget
// includes the initial view and every refresh after a goal change.
func Run(ctx context.Context, s *anewhand.Session, goal string, plan Planner, opts Options) (Result, error) {
	if s == nil || plan == nil || strings.TrimSpace(goal) == "" {
		return Result{}, errors.New("anewhand: session, goal and planner required")
	}
	var history []json.RawMessage
	f, err := s.Observe(ctx)
	for err == nil {
		view := f
		if !opts.Vision {
			view.JPEG = nil
		}
		turn := Turn{Goal: goal, Previous: slices.Clone(history), View: view, Tool: s.Spec()}
		raw, updated, errPlan := next(ctx, plan, turn, opts.Goals)
		if errPlan != nil {
			return Result{}, errPlan
		}
		if updated != "" {
			goal = updated
			history = nil
			f, err = s.Observe(ctx)
			continue
		}
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		var fields map[string]json.RawMessage
		if len(raw) > 64<<10 || !jsontext.Value(raw).IsValid() || json.Unmarshal(raw, &fields) != nil || len(fields) == 0 {
			return Result{}, errors.New("anewhand: expected a single JSON decision")
		}
		for _, key := range []string{"done", "blocked"} {
			if v, ok := fields[key]; ok {
				var answer string
				if len(fields) != 1 || json.Unmarshal(v, &answer) != nil || strings.TrimSpace(answer) == "" {
					return Result{}, errors.New("anewhand: invalid final decision")
				}
				if key == "blocked" {
					return Result{}, fmt.Errorf("planner stopped: %q", answer)
				}
				if opts.Check != nil && !opts.Check(f) {
					return Result{}, ErrUnverified
				}
				return Result{Answer: answer, Verified: opts.Check != nil, View: f}, nil
			}
		}
		f, err = s.Invoke(ctx, raw)
		if len(history) == 8 {
			history = history[1:]
		}
		history = append(history, slices.Clone(raw))
	}
	return Result{}, err
}

func next(ctx context.Context, plan Planner, turn Turn, goals <-chan string) (json.RawMessage, string, error) {
	if goals == nil {
		r, err := plan(ctx, turn)
		return r, "", err
	}
	type reply struct {
		raw json.RawMessage
		err error
	}
	pending, cancel := context.WithCancel(ctx)
	defer cancel()
	ready := make(chan reply, 1)
	go func() { r, err := plan(pending, turn); ready <- reply{r, err} }()
	for {
		select {
		case <-ctx.Done():
			return nil, "", ctx.Err()
		case goal, ok := <-goals:
			if !ok {
				goals = nil
				continue
			}
			if strings.TrimSpace(goal) == "" {
				continue
			}
			cancel()
			<-ready // serialize calls even while interrupting a pending plan
			return nil, goal, nil
		case r := <-ready:
			// If a decision and an update arrived together, discard the decision.
			for {
				select {
				case goal, ok := <-goals:
					if !ok {
						return r.raw, "", r.err
					}
					if strings.TrimSpace(goal) != "" {
						return nil, goal, nil
					}
				default:
					return r.raw, "", r.err
				}
			}
		}
	}
}
