package main

import (
	"bytes"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/anewverse/anewhand"
	"github.com/anewverse/anewhand/skycua"
)

func TestInstruments(t *testing.T) {
	for _, tc := range []struct {
		text string
		want reading
		ok   bool
	}{
		{"Trail\n0 m\n4712\nm\n0\nkm/h\nN\nCondition 100%", reading{Condition: 100}, true},
		{"羌塘\n42 m\n4680 m\n前方\n24 m\n39\nkm/h\nD3\n车况\n85%", reading{42, 39, 85}, true},
		{"Game\n1.20 km\n120 km/h\nCondition\n90%", reading{1200, 120, 90}, true},
		{"120 km/h\nD1", reading{}, false}, {"100 m\nloading", reading{}, false},
	} {
		r, ok := instruments(tc.text)
		if ok != tc.ok || r != tc.want {
			t.Errorf("HUD %q yielded %v %t", tc.text, r, ok)
		}
	}
}

// Opt in explicitly. The public game requires network and WebGL in Chrome.
func TestBopkuOffroad(t *testing.T) {
	if os.Getenv("ANEWHAND_TEST_BOPKU") != "1" {
		t.Skip("set ANEWHAND_TEST_BOPKU=1 for live Chrome driving")
	}
	var trace bytes.Buffer
	c := config{visible: os.Getenv("ANEWHAND_VISIBLE") == "1", out: os.Getenv("ANEWHAND_BOPKU_OUT"), meters: 50, timeout: 2 * time.Minute}
	if value := os.Getenv("ANEWHAND_BOPKU_METERS"); value != "" {
		meters, err := strconv.Atoi(value)
		if err != nil {
			t.Fatal(err)
		}
		c.meters = meters
	}
	r, err := drive(t.Context(), c, &trace)
	t.Log(trace.String())
	if err != nil {
		t.Fatal(err)
	}
	if r.Game == "" || r.Route == "" || !r.Verified || r.Peak.Speed < 10 || r.Start != (reading{Condition: 100}) || r.Stop.Meters-r.Start.Meters < c.meters || r.Stop.Speed != 0 || r.Stop.Condition != 100 {
		t.Fatal(r)
	}
	var held anewhand.Held
	for _, event := range r.Inputs {
		kind, k, _ := strings.Cut(event, " ")
		if err := held.Update(anewhand.Action{Action: kind, Key: k}); err != nil {
			t.Fatal(event, err)
		}
	}
	if !held.Empty() || !slices.Contains(r.Inputs, "key_down w") || c.meters >= 50 && r.Corrections == 0 || len(r.Inputs) < 2 || !slices.Equal(r.Inputs[len(r.Inputs)-2:], []string{"key_down Space", "key_up Space"}) {
		t.Fatal(r.Inputs)
	}
	t.Logf("verified %s, %d m, peak %d km/h, stopped at %d km/h", r.Route, r.Stop.Meters, r.Peak.Speed, r.Stop.Speed)
}

func TestDriveGuards(t *testing.T) {
	for _, text := range []string{"loading", "50 m\n0 km/h\n车况\n85%", "50 m\n0 km/h\n车况\n100%"} {
		p := pilot{phase: "drive", c: config{meters: 50}, since: time.Now(), started: time.Now(), log: io.Discard}
		q := skycua.Request{View: skycua.View{Text: text}}
		if op, err := p.decide(t.Context(), q); err == nil || len(op.Actions) != 0 {
			t.Fatal("continued with missing HUD, damage or a premature stop", op, err)
		}
	}
	p := pilot{phase: "brake", c: config{meters: 50}, since: time.Now(), started: time.Now(), log: io.Discard}
	p.Peak.Speed = 30
	for i, dist := range []string{"51", "52", "52", "52"} {
		q := skycua.Request{View: skycua.View{Text: dist + " m\n0 km/h\n车况\n100%"}}
		plan, err := p.decide(t.Context(), q)
		if err != nil {
			t.Fatal(err)
		}
		if i < 2 && plan.Actions[0].Kind != "wait" || i == 2 && plan.Actions[0].Kind != "key_up" || i == 3 && plan.Terminal != "finished" {
			t.Fatal(i, plan)
		}
	}
}

func TestSteerRespondsToMap(t *testing.T) {
	// Two samples from a visible-window run where a correction was needed
	// sooner. A straight, centered target should also release the wheel.
	delta, pulse := steer(-1.66, -.025, false)
	if delta <= 0 || pulse < 60*time.Millisecond {
		t.Fatal(delta, pulse)
	}
	target, hold := steer(3.54, .25, true)
	if target <= 0 || hold <= 0 {
		t.Fatal(target, hold)
	}
	if _, hold = steer(-2.65, 0, false); hold != 0 {
		t.Fatal(hold)
	}
	if delta, hold = steer(-8, .45, true); delta >= 0 || hold != 145*time.Millisecond {
		t.Fatal(delta, hold)
	}
}

// Replay visible controls and readings without a running game. The live test
// separately verifies that Chrome actually consumes the resulting key events.
func TestOffroadPilotReplay(t *testing.T) {
	p := pilot{phase: "lobby", c: config{meters: 50}, started: time.Now(), log: io.Discard}
	frame, err := skycua.Encoded(dashboard(t, 92, 0, true))
	if err != nil {
		t.Fatal(err)
	}
	q := skycua.NewRequest("Drive offroad", "browser", skycua.Fast, frame)
	step := func(view skycua.View) skycua.Plan {
		t.Helper()
		// Simulate a settled page and completed turn without wall-time sleeps.
		p.since = time.Now().Add(-2 * time.Second)
		p.holdUntil = time.Time{}
		q.View = view
		result, err := skycua.LocalPolicy(p.decide).Act(t.Context(), q)
		if err != nil {
			t.Fatalf("step %d: %v", q.Step, err)
		}
		q.Step++
		return result.Plan
	}
	for _, target := range []anewhand.Element{
		{Role: "button", Name: "Driving"},
		{Role: "a", Name: "18 plays\nOffroad\nDriving"},
		{Role: "button", Name: "Choose your trail"},
		{Role: "button", Name: "Drive · Desert"},
	} {
		target.Ref = 2
		view := skycua.View{Elements: []anewhand.Element{{Ref: 1, Role: "button", Name: "Other"}, target}}
		view.Elements[1].Disabled = true
		if plan := step(view); len(plan.Actions) != 1 || plan.Actions[0].Kind != "wait" {
			t.Fatalf("selected disabled control %q: %+v", target.Name, plan)
		}
		view.Elements[1].Disabled = false
		if plan := step(view); len(plan.Actions) != 1 || plan.Actions[0].Kind != "click" || plan.Actions[0].Ref != 2 {
			t.Fatalf("missed control %q: %+v", target.Name, plan)
		}
	}
	var held anewhand.Held
	for _, tc := range []struct{ hud, kind, key string }{
		{"0 m\n0 km/h", "key_down", "w"},
		{"5 m\n21 km/h", "key_down", "d"},
		{"6 m\n23 km/h", "key_up", "d"},
		{"10 m\n36 km/h", "key_up", "w"},
		{"35 m\n24 km/h", "key_down", "w"},
		{"50 m\n32 km/h", "key_up", "w"},
		{"51 m\n31 km/h", "key_down", "Space"},
		{"52 m\n18 km/h", "wait", ""},
		{"54 m\n0 km/h", "wait", ""},
		{"54 m\n0 km/h", "key_up", "Space"},
	} {
		plan := step(skycua.View{Text: tc.hud + "\nCondition 100%"})
		if len(plan.Actions) != 1 || plan.Actions[0].Kind != tc.kind || plan.Actions[0].Key != tc.key {
			t.Fatalf("%s: got %+v, want %s %s", tc.hud, plan, tc.kind, tc.key)
		}
		if tc.key != "" {
			if err := held.Update(anewhand.Action{Action: tc.kind, Key: tc.key}); err != nil {
				t.Fatal(err)
			}
		}
	}
	last := step(skycua.View{Text: "54 m\n0 km/h\nCondition 100%"})
	if !held.Empty() || last.Terminal != "finished" || p.Peak.Speed != 36 || p.Stop.Meters != 54 || p.Corrections != 1 {
		t.Fatalf("incomplete drive: %+v, held %+v", p.journey, held)
	}
}
