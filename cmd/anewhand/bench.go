package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/anewverse/anewhand"
	"github.com/anewverse/anewhand/browser"
	"github.com/anewverse/anewhand/skycua"
)

type measurement struct {
	Rounds           int     `json:"rounds"`
	Verified         bool    `json:"verified"`
	Realtime         bool    `json:"realtime"`
	Seed             uint64  `json:"seed"`
	LocateMedianMS   float64 `json:"locate_median_ms"`
	CycleMedianMS    float64 `json:"cycle_median_ms"`
	CycleP95MS       float64 `json:"cycle_p95_ms"`
	ActionsPerSecond float64 `json:"actions_per_second"`
}

func percentile(times []float64, p float64) float64 {
	sorted := slices.Sorted(slices.Values(times))
	return math.Round(100*sorted[int(math.Ceil(p*float64(len(sorted))))-1]) / 100
}

func benchmark(ctx context.Context, args []string, f *flag.FlagSet, out io.Writer) error {
	rounds := f.Int("rounds", 24, "number of moving targets, 1..120")
	seed := f.Uint64("seed", 1, "repeatable target layout seed")
	realtime := f.Bool("realtime", true, "use low-latency capture and dispatch")
	visible := f.Bool("visible", false, "show the muted Chrome window")
	save := f.String("save", "", "save the final receipt as a new JPEG")
	timeout := f.Duration("timeout", time.Minute, "whole benchmark deadline")
	if err := f.Parse(args); err != nil {
		return err
	}
	if *rounds < 1 || *rounds > 120 || *timeout <= 0 || f.NArg() != 0 {
		return errors.New("bench requires 1..120 rounds and a positive deadline")
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	s, err := browser.Open(ctx, browser.Config{HTML: board(*rounds, *seed), Visible: *visible}, anewhand.Options{AllowInput: true, MaxActions: *rounds + 1, Realtime: *realtime})
	if err != nil {
		return err
	}
	defer s.Close()
	var locate, cycles []float64
	var total float64
	opts := skycua.RunOptions{Mode: skycua.Fast, MaxSteps: *rounds, MaxOperations: *rounds, FrameLimit: -1, Platform: "game", StopOnCheck: true,
		Check: func(f anewhand.Frame) bool { return strings.Contains(f.Text, "All targets confirmed") },
		OnTurn: func(turn skycua.Turn) {
			locate = append(locate, turn.PolicyMS)
			cycle := turn.PolicyMS + turn.ExecutionMS
			cycles = append(cycles, cycle)
			total += cycle
		}}
	r, err := skycua.Run(ctx, s, "Click the amber target.", skycua.LocalPolicy(react), opts)
	if err != nil {
		return fmt.Errorf("benchmark failed after %d hits: %w", r.Operations, err)
	}
	if !r.Verified || r.Operations != *rounds || r.Steps != *rounds || total <= 0 {
		return errors.New("missing or premature receipt")
	}
	if err := saveFrame(*save, r.View); err != nil {
		return err
	}
	m := measurement{Rounds: r.Steps, Verified: r.Verified, Realtime: *realtime, Seed: *seed,
		LocateMedianMS: percentile(locate, .5), CycleMedianMS: percentile(cycles, .5), CycleP95MS: percentile(cycles, .95),
		ActionsPerSecond: math.Round(100000*float64(r.Operations)/total) / 100}
	return json.NewEncoder(out).Encode(m)
}

func react(ctx context.Context, q skycua.Request) (skycua.Plan, error) {
	// Only the current encoded pixels reach the locator, without control
	// labels, round number, random seed, previous actions or board coordinates.
	a, err := (skycua.Target{Color: "ff7043", MinPixels: 900}).Find(ctx, skycua.Request{Observation: q.Observation, Domain: "browser"})
	if err != nil {
		return skycua.Plan{}, err
	}
	return skycua.Plan{Actions: []skycua.Action{a}}, nil
}

// Only a hit advances the board. Native checkbox behavior and CSS control
// visibility so the receipt cannot be produced by an arbitrary click.
func board(rounds int, seed uint64) string {
	rng := rand.New(rand.NewPCG(seed, 29))
	var b strings.Builder
	b.WriteString(`<html lang=en><meta charset=utf-8><title>AnewHand • Visual response test</title>
<style>
*{box-sizing:border-box}body{margin:0;background:#101720;color:#f5f6fa;font:16px system-ui;display:grid;place-items:center;height:100vh}
main{width:960px}header,article,aside{display:flex;align-items:center;justify-content:space-between}
header{font-weight:670;font-size:22px;letter-spacing:-.5px;padding-bottom:24px;border-bottom:1px solid #343e4d}
small,aside,span{color:#9eafc5;font:14px ui-monospace,monospace;letter-spacing:1px}
header strong{color:#b6f8cf}h1{font-size:34px;margin:26px 0;letter-spacing:-1px;font-weight:560}
div{display:grid;grid-template-columns:repeat(6,1fr);gap:12px}
i{height:105px;display:grid;place-items:center;background:#1a2432;border:1px solid #293447;border-radius:13px}
i:empty:before{content:"";border-radius:50%;width:8px;height:8px;background:#3c4a61}
label{cursor:pointer;border-radius:50%;width:55px;height:55px;background:#ff7043;box-shadow:0 0 0 8px #ff70431a}
aside{padding-top:27px;font-size:12px}progress{width:220px;accent-color:#b6f8cf}
input,input:checked+section,input:not(:checked)~input+section,input:not(:checked)~footer{display:none}
footer{height:548px;display:grid;align-content:center;text-align:center;justify-items:center}
footer b{font-size:120px;letter-spacing:-8px;font-weight:540;color:#b6f8cf;line-height:1.1}
</style><main><header><strong>AnewHand</strong><small>VISUAL RESPONSE TEST</small></header>`)
	last := -1
	for round := range rounds {
		hit := rng.IntN(24)
		for hit == last {
			hit = rng.IntN(24)
		}
		last = hit
		fmt.Fprintf(&b, `<input id=r%d type=checkbox><section><article><h1>Find the amber dot</h1><span>%02d / %02d</span></article><div>`, round, round+1, rounds)
		for j := range 24 {
			if j == hit {
				fmt.Fprintf(&b, `<i><label for=r%d></label></i>`, round)
			} else {
				b.WriteString(`<i></i>`)
			}
		}
		fmt.Fprintf(&b, `</div><aside>LOCAL CHROME <progress max="%d" value="%d"></progress></aside></section>`, rounds, round)
	}
	fmt.Fprintf(&b, `<footer><b>%d / %d</b><h1>All targets confirmed</h1><span>OFFLINE &nbsp; · &nbsp; 1280 × 800 &nbsp; · &nbsp; JPEG</span></footer></main></html>`, rounds, rounds)
	return b.String()
}
