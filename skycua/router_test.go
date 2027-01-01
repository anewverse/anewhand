package skycua

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func TestSplitRouter(t *testing.T) {
	cases := []struct {
		name                     string
		score                    float64
		state                    Routing
		fast, slow, reason, want string
		attempts                 []string
	}{
		{"ordinary", .8, Routing{}, "click", "ok", "fast_default", "fast", []string{"fast"}},
		{"uncertain", .81, Routing{}, "click", "ok", "uncertainty", "native", []string{"fast", "native"}},
		{"stalled", .1, Routing{Stall: true}, "click", "retry", "stall", "native", []string{"fast", "native", "native"}},
		{"sticky", 0, Routing{Sticky: 1}, "click", "ok", "sticky", "native", []string{"native"}},
		{"reserve", .99, Routing{Verify: true, MaxSlow: 1, Sticky: 1}, "click", "ok", "fast_default", "fast", []string{"fast"}},
		{"refuse false finish", .1, Routing{Verify: true, MaxSlow: 1}, "finished", "retry", "verify_finish", "native", []string{"fast", "native", "native"}},
		{"no unchecked finish", .1, Routing{Verify: true}, "finished", "truncated_output", "", "", nil},
		{"spent", 0, Routing{Verify: true, MaxSlow: 2, Escalations: 2}, "finished", "ok", "", "", nil},
		{"fast infeasible", 0, Routing{Verify: true}, "infeasible", "ok", "fast_default", "fast", []string{"fast"}},
		{"invalid fast", .1, Routing{}, "invalid_model_output", "ok", "invalid_model_output", "native", []string{"fast", "native"}},
		{"slow format failure", 1, Routing{}, "click", "invalid_model_output", "uncertainty", "fast", []string{"fast", "native"}},
		{"infra", 1, Routing{}, "click", "timeout", "", "", nil},
		{"fast infra", .2, Routing{}, "server_error", "ok", "", "", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q := request(t)
			q.Routing = tc.state
			var calls []string
			fast := PolicyFunc(func(_ context.Context, r Request) (Result, error) {
				if r.Mode != Fast || r.Routing.Verify {
					t.Fatal(r.Mode)
				}
				calls = append(calls, "fast")
				plan := click(.1, .1)
				switch tc.fast {
				case "invalid_model_output", "server_error":
					return baseFailure(r, "fast", tc.fast), errors.New("failed fast")
				case "finished", "infeasible":
					plan = Plan{Terminal: tc.fast}
				}
				v := okResult(r, "fast", "fast_default", plan)
				v.Route.Uncertainty = &tc.score
				v.Usage = map[string]*int{"input_tokens": new(2)}
				return v, nil
			})
			slow := PolicyFunc(func(_ context.Context, r Request) (Result, error) {
				if r.Mode != Native {
					t.Fatal(r.Mode)
				}
				if tc.fast == "finished" && r.Context["slow_plan_handoff"] != false {
					t.Fatal("handoff on verification")
				}
				calls = append(calls, "native")
				switch tc.slow {
				case "retry":
					if r.MaxNewTokens == 0 {
						return baseFailure(r, "native", "truncated_output"), errors.New("truncated")
					}
					if r.MaxNewTokens != 4096 {
						t.Fatal(r.MaxNewTokens)
					}
				case "ok":
				default:
					return baseFailure(r, "native", tc.slow), errors.New("failed slow")
				}
				v := okResult(r, "native", "native", click(.8, .7))
				v.Usage = map[string]*int{"input_tokens": new(4)}
				return v, nil
			})
			result, err := (Router{Fast: fast, Slow: slow}).Act(t.Context(), q)
			if tc.want == "" {
				if err == nil {
					t.Fatal("unsafe success", result)
				}
				return
			}
			if err != nil || result.Route.Accepted != tc.want || result.Route.Reason != tc.reason || !slices.Equal(tc.attempts, result.Route.Attempted) || !slices.Equal(calls, tc.attempts) {
				t.Fatal(err, calls, result.Route)
			}
			if tc.want == "fast" && len(tc.attempts) > 1 && !result.Route.Fallback {
				t.Fatal("missing fallback")
			}
			if tc.want == "native" && tc.fast == "click" && tc.name != "sticky" && *result.Usage["input_tokens"] != 6 {
				t.Fatal("cost")
			}
			if q.Context["slow_plan_handoff"] != true {
				t.Fatal("mutated caller context")
			}
		})
	}
}

func TestStallDetection(t *testing.T) {
	var e episode
	track := func(name string, x float64) {
		e.history = append(e.history, HistoryItem{Accepted: name, Plan: click(x, .2)})
	}
	track("fast", .20)
	if !e.routing(true, 0).Stall {
		t.Fatal("identical frame")
	}
	track("fast", .22)
	if e.routing(false, 0).RepeatCount != 1 {
		t.Fatal("near repeat")
	}
	track("fast", .5)
	track("fast", .20)
	track("fast", .5)
	if !e.routing(false, 2).Stall {
		t.Fatal("A-B-A-B")
	}
	track("native", .5)
	if e.routing(true, 0).Stall {
		t.Fatal("native did not reset stall")
	}
	if Equivalent(click(.2, .2), click(.2, .23)) {
		t.Fatal("different targets")
	}
}
