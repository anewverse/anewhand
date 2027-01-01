package skycua

import (
	"context"
	"errors"
	"math"
	"slices"
	"time"
)

// Router is for independently deployed policies. A unified reference service
// already performs routing and should instead be called directly with Client.
type Router struct {
	Fast, Slow Policy
	// Uncertainty above Threshold requests a slow decision. Zero defaults to 0.8.
	Threshold float64
}

func okResult(q Request, name, reason string, plan Plan) Result {
	if plan.Actions == nil {
		plan.Actions = []Action{}
	}
	plan.Protocol = Coordinates
	return Result{Version: 1, ID: q.ID, Status: "ok", Route: Route{Accepted: name, Attempted: []string{name}, Reason: reason}, Plan: plan}
}

func outputFailure(r Result) bool {
	return slices.Contains([]string{"invalid_model_output", "truncated_output", "unsupported_action"}, r.Failure)
}
func baseFailure(q Request, name, kind string) Result {
	r := okResult(q, name, kind, Plan{})
	r.Status = "error"
	r.Failure = kind
	return r
}

// A route may be retried only for truncated predictions, never after dispatch.
func (r Router) Act(ctx context.Context, q Request) (Result, error) {
	if err := q.Validate(); err != nil {
		return Result{}, err
	}
	if r.Fast == nil || r.Slow == nil || math.IsNaN(r.Threshold) || r.Threshold < 0 || r.Threshold > 1 {
		return Result{}, errors.New("skycua: invalid split router")
	}
	if q.Mode == Direct || q.Mode == Native {
		return r.Slow.Act(ctx, q)
	}
	if q.Mode == Fast {
		return r.Fast.Act(ctx, q)
	}
	limit := r.Threshold
	if limit == 0 {
		limit = .8
	}
	state := q.Routing
	remaining := math.MaxInt
	if state.MaxSlow > 0 {
		remaining = state.MaxSlow - state.Escalations
	}
	reserve := 0
	if state.Verify {
		reserve = 1
	}
	allow := remaining > reserve
	reason := ""
	var fast Result
	var attempts []string
	if state.Sticky > 0 && allow {
		reason = "sticky"
	} else {
		req := q
		req.Mode = Fast
		req.Routing = Routing{}
		var err error
		fast, err = r.Fast.Act(ctx, req)
		if err != nil && !outputFailure(fast) {
			return Result{}, err
		}
		if fast.ID != q.ID || fast.Version != 1 {
			return Result{}, errors.New("skycua: invalid fast response identity")
		}
		if fast.Status == "ok" {
			if err := fast.check(req); err != nil {
				return Result{}, err
			}
		} else if !outputFailure(fast) || !allow {
			if err != nil {
				return fast, err
			}
			return fast, fast.check(req)
		}
		attempts = append(attempts, "fast")
		score := fast.Route.Uncertainty
		if score == nil {
			score = fast.Route.Entropy
		}
		switch {
		case fast.Status != "ok":
			reason = fast.Failure
		case fast.Plan.Terminal == "finished" && state.Verify:
			if remaining < 1 {
				return baseFailure(q, "fast", "unsupported_action"), errors.New("skycua: finish verification budget exhausted")
			}
			reason = "verify_finish"
		case !allow:
			return fast, nil
		case state.Stall:
			reason = "stall"
		case score != nil && (*score > limit || math.IsNaN(*score)):
			reason = "uncertainty"
		default:
			return fast, nil
		}
	}
	req := q
	req.Mode = Native
	req.Routing = Routing{}
	req.Context = cloneContext(q.Context)
	if q.Domain == "desktop" && q.Context["slow_plan_handoff"] == true && q.Context["preserve_thinking"] != true && q.Context["repeat_stall_native"] != true {
		req.Context["actions_only_slow_history"] = true
	}
	if reason == "verify_finish" {
		req.Context["slow_plan_handoff"] = false
		req.Context["feedback"] = "Verify completion against the current screen. Continue only if unfinished."
	}
	slow, err := r.Slow.Act(ctx, req)
	attempts = append(attempts, "native")
	if slow.Status == "error" && slow.ID == q.ID && slow.Version == 1 && slow.Failure == "truncated_output" && (req.MaxNewTokens < 4096 || reason == "verify_finish") {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		if reason == "verify_finish" {
			req.MaxNewTokens = min(8192, max(4096, req.MaxNewTokens*2))
		} else {
			req.MaxNewTokens = 4096
		}
		previous := slow
		slow, err = r.Slow.Act(ctx, req)
		addCosts(&slow, previous)
		attempts = append(attempts, "native")
	}
	if err != nil && !outputFailure(slow) {
		return Result{}, err
	}
	if slow.ID != q.ID || slow.Version != 1 {
		return Result{}, errors.New("skycua: invalid native response identity")
	}
	if slow.Status == "ok" {
		if err = slow.check(req); err != nil {
			return Result{}, err
		}
	} else if reason != "verify_finish" && q.Domain != "grounding" && fast.Status == "ok" && outputFailure(slow) {
		fast.Route.Attempted, fast.Route.Fallback, fast.Route.Reason, fast.Failure = attempts, true, reason, slow.Failure
		addCosts(&fast, slow)
		return fast, fast.check(q)
	}
	slow.Route.Attempted, slow.Route.Reason = attempts, reason
	slow.Route.Uncertainty, slow.Route.Entropy = fast.Route.Uncertainty, fast.Route.Entropy
	addCosts(&slow, fast)
	return slow, slow.check(q)
}

func cloneContext(in map[string]any) map[string]any {
	out := make(map[string]any, len(in)+2)
	for k, v := range in {
		out[k] = v
	}
	return out
}
func addCosts(latest *Result, earlier Result) {
	latest.Usage = sumMaps(latest.Usage, earlier.Usage)
	latest.Timing = sumMaps(latest.Timing, earlier.Timing)
}
func sumMaps[T int | float64](x, y map[string]*T) map[string]*T {
	out := make(map[string]*T, len(x))
	for k, v := range x {
		out[k] = v
	}
	for k, v := range y {
		if v == nil {
			continue
		}
		n := *v
		if prev := out[k]; prev != nil {
			n += *prev
		}
		out[k] = &n
	}
	return out
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
