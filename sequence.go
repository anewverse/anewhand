package anewhand

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// SequenceError reports how many actions were confirmed before a plan stopped.
// Never repeat a prefix. ErrUncertain also prohibits replay of the failing action.
type SequenceError struct {
	Completed int
	Cause     error
}

func (e *SequenceError) Error() string {
	return fmt.Sprintf("computer_use: sequence stopped after %d completed operations: %v", e.Completed, e.Cause)
}
func (e *SequenceError) Unwrap() error { return e.Cause }

// Sequence executes one bounded plan without interleaving other callers.
// Supply the observed frame token on each input. All parameters and the
// budget are checked before dispatch. Only the first action can refer to a
// numbered element. Later actions use the preceding operation's fresh frame.
func (s *Session) Sequence(ctx context.Context, frameID string, commands []json.RawMessage) (Frame, error) {
	return s.SequenceUntil(ctx, frameID, commands, nil)
}

var ErrInterrupted = errors.New("computer_use: sequence interrupted before next input")

// SequenceUntil checks stop at each dispatch boundary, never in the middle
// of an input. The callback runs under the session lock and must not reenter.
// On interruption the caller receives the confirmed prefix and ErrInterrupted.
func (s *Session) SequenceUntil(ctx context.Context, frameID string, commands []json.RawMessage, stop func() bool) (Frame, error) {
	if len(commands) == 0 || len(commands) > 128 {
		return Frame{}, errors.New("computer_use: expected 1..128 operations")
	}
	actions := make([]Action, len(commands))
	for i, b := range commands {
		a, err := s.decode(b)
		if err != nil {
			return Frame{}, fmt.Errorf("operation %d: %w", i+1, err)
		}
		if a.Action != "screenshot" && a.Frame != frameID || i > 0 && a.Ref != 0 {
			return Frame{}, ErrStale
		}
		actions[i] = a
	}
	if err := s.lock(ctx); err != nil {
		return Frame{}, err
	}
	defer func() { <-s.gate }()
	if s.uncertain {
		return Frame{}, ErrUncertain
	}
	if frameID == "" || frameID != s.latest.FrameID {
		return Frame{}, ErrStale
	}
	if len(actions) > s.opts.MaxActions-s.attempts {
		return Frame{}, ErrLimit
	}
	if guard, ok := s.driver.(interface{ CheckSequence([]Action) error }); ok {
		if err := guard.CheckSequence(actions); err != nil {
			return Frame{}, err
		}
	}
	var f Frame
	for i, a := range actions {
		if stop != nil && stop() {
			return f, &SequenceError{i, errors.Join(ErrInterrupted, s.releaseLocked())}
		}
		if a.Action != "screenshot" {
			a.Frame = s.latest.FrameID
		}
		step, cancel := context.WithTimeout(ctx, 20*time.Second)
		next, err := s.performLocked(step, a)
		cancel()
		if err != nil {
			return f, &SequenceError{i, err}
		}
		f = next
	}
	return f, nil
}
