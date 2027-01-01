// Package planning coordinates goal replacement at a decision boundary.
package planning

import (
	"context"
	"strings"
)

// Pending reads only updates which have already arrived. A closed channel
// leaves the current goal in effect.
func Pending(goals <-chan string) string {
	for {
		select {
		case goal, ok := <-goals:
			if !ok {
				return ""
			}
			if strings.TrimSpace(goal) != "" {
				return goal
			}
		default:
			return ""
		}
	}
}

// Next cancels only inference. Never run input dispatch inside plan.
// Once an edit is observed we join the planner and discard its result.
func Next[T any](ctx context.Context, goals <-chan string, plan func(context.Context) (T, error)) (T, string, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, "", err
	}
	if goals == nil {
		r, err := plan(ctx)
		return r, "", err
	}
	if updated := Pending(goals); updated != "" {
		return zero, updated, nil
	}
	type reply struct {
		result T
		err    error
	}
	pending, cancel := context.WithCancel(ctx)
	defer cancel()
	ready := make(chan reply, 1)
	go func() { r, err := plan(pending); ready <- reply{r, err} }()
	for {
		select {
		case <-ctx.Done():
			return zero, "", ctx.Err()
		case goal, ok := <-goals:
			if !ok {
				goals = nil
				continue
			}
			if strings.TrimSpace(goal) == "" {
				continue
			}
			cancel()
			select {
			case <-ready:
				return zero, goal, nil
			case <-ctx.Done():
				return zero, "", ctx.Err()
			}
		case r := <-ready:
			if updated := Pending(goals); updated != "" {
				return zero, updated, nil
			}
			return r.result, "", r.err
		}
	}
}
