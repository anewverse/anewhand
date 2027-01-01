// Command bopku exercises a real Chrome session using only visible controls,
// the instrument panel and keyboard input. It never addresses the game URL
// directly, evaluates game code or reads internal simulation state.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/anewverse/anewhand"
	"github.com/anewverse/anewhand/browser"
	"github.com/anewverse/anewhand/skycua"
)

func main() {
	var c config
	flag.BoolVar(&c.visible, "visible", false, "show the isolated, muted Chrome window")
	flag.StringVar(&c.out, "out", "", "new directory for milestone JPEGs and a report")
	flag.StringVar(&c.executable, "chrome", "", "path to Google Chrome")
	flag.IntVar(&c.meters, "meters", 50, "minimum distance before braking (10..200 meters)")
	flag.DurationVar(&c.timeout, "timeout", 2*time.Minute, "whole driving test deadline")
	flag.Parse()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	report, err := drive(ctx, c, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err = json.NewEncoder(os.Stdout).Encode(report); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type config struct {
	visible         bool
	executable, out string
	meters          int
	timeout         time.Duration
}
type reading struct {
	Meters    int `json:"meters"`
	Speed     int `json:"km_h"`
	Condition int `json:"condition_percent"`
}
type journey struct {
	Game        string   `json:"game"`
	Route       string   `json:"route"`
	GoalMeters  int      `json:"goal_meters"`
	Corrections int      `json:"steering_corrections"`
	Start       reading  `json:"start"`
	Peak        reading  `json:"peak"`
	Stop        reading  `json:"stop"`
	Inputs      []string `json:"inputs"`
	Decisions   int      `json:"decisions"`
	DurationMS  int      `json:"duration_ms"`
	Verified    bool     `json:"verified"`
}

// Samples are visible instrument readings and the next proposed operation.
// No framework or simulator state is needed to audit the stop.
type sample struct {
	Step    int    `json:"step"`
	Elapsed int64  `json:"elapsed_ms"`
	Phase   string `json:"phase"`
	reading
	Trail   *float64 `json:"trail_offset_px,omitempty"`
	Heading *float64 `json:"heading_radians,omitempty"`
	Action  string   `json:"action,omitempty"`
	Key     string   `json:"key,omitempty"`
}

var (
	odometer    = regexp.MustCompile(`(?m)^[ \t]*([0-9]+(?:\.[0-9]+)?)\s*(km|m)[ \t]*$`)
	speedometer = regexp.MustCompile(`(?m)^[ \t]*([0-9]{1,3})\s*km/h(?:\s|$)`)
	condition   = regexp.MustCompile(`(?i)(?:车况|condition)\s*([0-9]{1,3})\s*%`)
)

func instruments(text string) (reading, bool) {
	d := odometer.FindStringSubmatch(text)
	v := speedometer.FindStringSubmatch(text)
	c := condition.FindStringSubmatch(text)
	if d == nil || v == nil || c == nil {
		return reading{}, false
	}
	dist, err := strconv.ParseFloat(d[1], 64)
	if err != nil {
		return reading{}, false
	}
	if d[2] == "km" {
		dist *= 1000
	}
	speed, _ := strconv.Atoi(v[1])
	health, _ := strconv.Atoi(c[1])
	return reading{Meters: int(dist + .5), Speed: speed, Condition: health}, true
}

type pilot struct {
	c config
	journey
	log                  io.Writer
	phase                string
	since                time.Time
	attempts, stationary int
	throttle             bool
	steering             string
	steered              time.Time
	holdUntil            time.Time
	started              time.Time
	samples              bytes.Buffer
}

func (p *pilot) save(name string, data []byte) error {
	if p.c.out == "" {
		return nil
	}
	return os.WriteFile(filepath.Join(p.c.out, name), data, 0600)
}
func (p *pilot) progress(next string) {
	p.phase = next
	p.since = time.Now()
	p.attempts = 0
}
func action(a skycua.Action) skycua.Plan { return skycua.Plan{Actions: []skycua.Action{a}} }
func pause(ms int) skycua.Plan           { return action(skycua.Action{Kind: "wait", DurationMS: &ms}) }
func (p *pilot) key(kind, key string) skycua.Plan {
	p.Inputs = append(p.Inputs, kind+" "+key)
	fmt.Fprintln(p.log, "  ", kind, key)
	return action(skycua.Action{Kind: kind, Key: key})
}
func (p *pilot) await(q skycua.Request) (skycua.Plan, error) {
	p.attempts++
	if time.Since(p.since) > 25*time.Second || p.attempts >= 70 {
		return skycua.Plan{}, fmt.Errorf("timed out at %s. Visible text %q", p.phase, []rune(q.View.Text)[:min(480, len([]rune(q.View.Text)))])
	}
	return pause(300), nil
}
func (p *pilot) choose(q skycua.Request, next, file string, match func(anewhand.Element) bool) (skycua.Plan, error) {
	var hit *anewhand.Element
	for _, e := range q.View.Elements {
		if !e.Disabled && match(e) {
			if hit != nil {
				return skycua.Plan{}, fmt.Errorf("ambiguous %s control", p.phase)
			}
			hit = &e
		}
	}
	if hit == nil {
		return p.await(q)
	}
	if err := p.save(file+".jpg", q.Observation.Data); err != nil {
		return skycua.Plan{}, err
	}
	if next == "garage" {
		p.Game = strings.Join(strings.Fields(hit.Name), " ")
	}
	if next == "start" {
		p.Route = strings.Join(strings.Fields(hit.Name), " ")
	}
	fmt.Fprintf(p.log, "%s  click %q\n", p.phase, hit.Name)
	p.progress(next)
	return action(skycua.Action{Kind: "click", Ref: hit.Ref}), nil
}

func (p *pilot) decide(_ context.Context, q skycua.Request) (next skycua.Plan, failure error) {
	button := func(names ...string) func(anewhand.Element) bool {
		return func(e anewhand.Element) bool {
			return e.Role == "button" && slices.Contains(names, strings.TrimSpace(e.Name))
		}
	}
	switch p.phase {
	case "lobby":
		return p.choose(q, "driving", "01-lobby", button("驾驶", "Driving"))
	case "driving":
		return p.choose(q, "garage", "02-driving", func(e anewhand.Element) bool {
			if e.Role != "a" && e.Role != "link" {
				return false
			}
			for _, line := range strings.Split(e.Name, "\n") {
				if name := strings.TrimSpace(line); name == "全地形越野" || name == "Offroad" {
					return true
				}
			}
			return false
		})
	case "garage":
		if time.Since(p.since) < time.Second {
			return pause(250), nil
		}
		return p.choose(q, "trails", "03-garage", button("选择路线", "Choose your trail"))
	case "trails":
		return p.choose(q, "start", "04-trails", func(e anewhand.Element) bool {
			return e.Role == "button" && (strings.HasPrefix(e.Name, "出发 · ") || strings.HasPrefix(e.Name, "Drive · "))
		})
	}
	r, ok := instruments(q.View.Text)
	if !ok {
		if p.phase != "start" {
			return skycua.Plan{}, errors.New("driving instruments disappeared, releasing input")
		}
		return p.await(q)
	}
	sample := sample{Step: q.Step, Elapsed: time.Since(p.started).Milliseconds(), Phase: p.phase, reading: r}
	if p.c.out != "" {
		defer func() {
			if len(next.Actions) > 0 {
				sample.Action, sample.Key = next.Actions[0].Kind, next.Actions[0].Key
			} else {
				sample.Action = next.Terminal
			}
			if err := json.NewEncoder(&p.samples).Encode(sample); err != nil {
				failure = errors.Join(failure, err)
			}
		}()
	}
	if r.Condition != 100 {
		return skycua.Plan{}, fmt.Errorf("vehicle damage at %d m: %d%% condition", r.Meters, r.Condition)
	}
	if time.Since(p.since) > 45*time.Second {
		return skycua.Plan{}, fmt.Errorf("no progress in %s at %d m, %d km/h", p.phase, r.Meters, r.Speed)
	}
	if r.Speed > p.Peak.Speed {
		p.Peak = r
	}
	fmt.Fprintf(p.log, "%-13s %3d m  %3d km/h\n", p.phase, r.Meters, r.Speed)
	switch p.phase {
	case "start":
		if time.Since(p.since) < time.Second {
			return pause(250), nil
		}
		if r.Speed != 0 || r.Meters != 0 {
			return skycua.Plan{}, errors.New("unexpected nonzero starting instruments")
		}
		if err := p.save("05-start.jpg", q.Observation.Data); err != nil {
			return skycua.Plan{}, err
		}
		p.Start = r
		p.progress("drive")
		p.throttle = true
		return p.key("key_down", "w"), nil
	case "drive":
		if p.steering != "" {
			// A faster screenshot should not shorten the turn to a near
			// zero-length tap. Account for the next observation as well.
			if left := time.Until(p.holdUntil); left > 25*time.Millisecond {
				return pause(max(1, int(left.Milliseconds())-40)), nil
			}
			key := p.steering
			p.steering = ""
			p.steered = time.Now()
			return p.key("key_up", key), nil
		}
		if r.Meters-p.Start.Meters < p.c.meters {
			if r.Speed >= 34 && p.throttle {
				p.throttle = false
				return p.key("key_up", "w"), nil
			}
			if r.Speed <= 25 && !p.throttle {
				p.throttle = true
				return p.key("key_down", "w"), nil
			}
			if r.Speed >= 10 && time.Since(p.steered) > 190*time.Millisecond {
				dx, angle, err := guidance(q.Observation.Data)
				if err != nil {
					return skycua.Plan{}, err
				}
				incoming := strings.Contains(q.View.Text, "对向来车") || strings.Contains(strings.ToLower(q.View.Text), "oncoming traffic")
				delta, hold := steer(dx, angle, incoming)
				sample.Trail, sample.Heading = &dx, &angle
				fmt.Fprintf(p.log, "   trail %+.1f  heading %+.3f  correction %+.3f\n", dx, angle, delta)
				if hold > 0 {
					p.Corrections++
					p.steering = "d"
					if delta < 0 {
						p.steering = "a"
					}
					p.holdUntil = time.Now().Add(hold)
					return p.key("key_down", p.steering), nil
				}
			}
			return pause(110), nil
		}
		if r.Speed < 5 {
			return skycua.Plan{}, errors.New("distance reached without positive driving speed")
		}
		if err := p.save("06-driving.jpg", q.Observation.Data); err != nil {
			return skycua.Plan{}, err
		}
		if p.throttle {
			p.progress("coast")
			return p.key("key_up", "w"), nil
		}
		fallthrough
	case "coast":
		p.progress("brake")
		return p.key("key_down", "Space"), nil
	case "brake":
		if r.Speed != 0 {
			p.stationary = 0
			return pause(150), nil
		}
		p.stationary++
		if p.stationary < 2 {
			p.Stop = r
			return pause(200), nil
		}
		if r.Meters != p.Stop.Meters {
			p.Stop = r
			return pause(200), nil
		}
		p.progress("stopped")
		return p.key("key_up", "Space"), nil
	case "stopped":
		if r.Speed != 0 || r.Meters != p.Stop.Meters || r.Meters < p.c.meters || p.Peak.Speed < 10 {
			return skycua.Plan{}, errors.New("failed to confirm full stop")
		}
		if err := p.save("07-stopped.jpg", q.Observation.Data); err != nil {
			return skycua.Plan{}, err
		}
		return skycua.Plan{Terminal: "finished"}, nil
	}
	return skycua.Plan{}, errors.New("unexpected driving state")
}

func steer(dx, heading float64, oncoming bool) (float64, time.Duration) {
	// Aim to the right of the trail center. Keep extra clearance on
	// approach and reduce the pulse as the heading converges.
	lane := 2.65
	if oncoming {
		lane = 3.10
	}
	delta := math.Atan2(dx+lane, 20) - heading
	if math.Abs(delta) < .039 {
		return delta, 0
	}
	return delta, time.Duration(min(145, max(62, int(math.Abs(delta)*870)))) * time.Millisecond
}

func drive(parent context.Context, c config, log io.Writer) (journey, error) {
	if c.meters < 10 || c.meters > 200 || c.timeout <= 0 {
		return journey{}, errors.New("expected 10..200 meters and a positive timeout")
	}
	if c.out != "" {
		if err := os.Mkdir(c.out, 0700); err != nil {
			return journey{}, err
		}
	}
	ctx, cancel := context.WithTimeout(parent, c.timeout)
	defer cancel()
	s, err := browser.Open(ctx, browser.Config{URL: "https://bopku.com", Width: 1280, Height: 800, Visible: c.visible, Executable: c.executable},
		anewhand.Options{AllowInput: true, ExtendedInput: true, Realtime: true, MaxActions: 360})
	if err != nil {
		return journey{}, err
	}
	defer s.Close()
	p := &pilot{c: c, log: log, started: time.Now(), journey: journey{GoalMeters: c.meters}}
	p.progress("lobby")
	result, err := skycua.Run(ctx, s, "Choose Offroad, drive, steer, and brake.", skycua.LocalPolicy(p.decide),
		skycua.RunOptions{Mode: skycua.Fast, Domain: "browser", Platform: "game", FrameLimit: -1, MaxSteps: 350, Check: func(f anewhand.Frame) bool {
			r, ok := instruments(f.Text)
			return ok && p.phase == "stopped" && r.Condition == 100 && r == p.Stop && r.Speed == 0 && p.Stop.Meters-p.Start.Meters >= c.meters && p.Peak.Speed >= 10
		}})
	p.Decisions = result.Steps
	p.DurationMS = int(result.ElapsedMS + .5)
	p.Verified = result.Verified
	if p.samples.Len() > 0 {
		err = errors.Join(err, p.save("observations.jsonl", p.samples.Bytes()))
	}
	if err != nil {
		if len(result.View.JPEG) > 0 {
			err = errors.Join(err, p.save("failed.jpg", result.View.JPEG))
		}
		return journey{}, fmt.Errorf("bopku %s: %w", p.phase, err)
	}
	if !p.Verified {
		return journey{}, errors.New("no verified driving result")
	}
	data, err := json.MarshalIndent(p.journey, "", "  ")
	if err == nil {
		err = p.save("drive.json", append(data, '\n'))
	}
	return p.journey, err
}
