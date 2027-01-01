package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/anewverse/anewhand"
	"github.com/anewverse/anewhand/agent"
	"github.com/anewverse/anewhand/skycua"
)

type control struct {
	provider, mode, endpoint, slowEndpoint, socket string
	color, template, platform                      string
	tolerance, minPixels                           int
	wireJSON, trace, stopOnExpect                  bool
	steps, history, slowSteps, sticky, tokens      int
}

func (o *control) flags(f *flag.FlagSet, command string) {
	f.StringVar(&o.endpoint, "endpoint", "", "SkyCUA base URL (ANEWHAND_SKYCUA_ENDPOINT or http://127.0.0.1:8000)")
	f.StringVar(&o.socket, "socket", "", "optional local SkyCUA Unix socket")
	if command == "ready" {
		return
	}
	provider, providers := "chat", "chat, skycua, or local (one exact control label or pixel match)"
	if command == "predict" {
		provider, providers = "skycua", "skycua or local (color or template)"
	}
	f.StringVar(&o.provider, "provider", provider, providers)
	f.StringVar(&o.mode, "mode", "", "SkyCUA mode: dual, fast, native or direct")
	f.StringVar(&o.slowEndpoint, "slow-endpoint", "", "optional separate native endpoint for dual mode")
	f.BoolVar(&o.wireJSON, "wire-json", false, "send base64 JSON to SkyCUA instead of binary multipart")
	f.IntVar(&o.tokens, "max-tokens", 0, "optional SkyCUA output token limit")
	f.StringVar(&o.color, "color", "", "local RGB hex color (RRGGBB)")
	f.StringVar(&o.template, "template", "", "local same-scale image crop, PNG or JPEG")
	f.IntVar(&o.tolerance, "tolerance", 0, "local color or crop tolerance, 0 for default")
	f.IntVar(&o.minPixels, "min-pixels", 0, "local color minimum connected pixels, 0 for default")
	if command == "predict" {
		return
	}
	f.BoolVar(&o.trace, "trace", false, "write decision routes and timing as JSON to stderr")
	f.StringVar(&o.platform, "platform", "", "optional visual platform hint, e.g. game")
	f.IntVar(&o.steps, "steps", 32, "maximum visual policy decisions, independent of -limit")
	f.IntVar(&o.history, "history", 9, "previous visual frames, 1..9 or -1 for current only")
	f.IntVar(&o.slowSteps, "slow-steps", 0, "slow turn cap in dual mode, 0 for unlimited")
	f.IntVar(&o.sticky, "sticky", 0, "additional slow turns after escalation")
	f.BoolVar(&o.stopOnExpect, "stop-on-expect", false, "stop immediately on the verified visual text condition")
}

func (o control) client() (*skycua.Client, error) {
	endpoint := o.endpoint
	if endpoint == "" {
		endpoint = os.Getenv("ANEWHAND_SKYCUA_ENDPOINT")
	}
	if endpoint == "" {
		endpoint = "http://127.0.0.1:8000"
	}
	return skycua.NewClient(endpoint, skycua.ClientOptions{JSON: o.wireJSON, Socket: o.socket, Token: os.Getenv("ANEWHAND_SKYCUA_TOKEN")})
}

func readImage(name string) ([]byte, error) {
	file, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	b, err := io.ReadAll(io.LimitReader(file, skycua.MaxBody+1))
	if len(b) > skycua.MaxBody {
		return nil, errors.New("image exceeds 96 MiB")
	}
	return b, err
}

func (o control) policy(vision, predicting bool) (skycua.Policy, skycua.Mode, func(), error) {
	if o.provider == "local" {
		if o.mode != "" && o.mode != "fast" || o.endpoint != "" || o.slowEndpoint != "" || o.socket != "" || o.wireJSON || o.tokens != 0 || o.sticky != 0 || o.slowSteps != 0 {
			return nil, "", nil, errors.New("local uses the fast in-process controller without endpoints or model options")
		}
		t := skycua.Target{Color: o.color, Tolerance: o.tolerance, MinPixels: o.minPixels}
		if o.template != "" {
			data, err := readImage(o.template)
			if err != nil {
				return nil, "", nil, err
			}
			if len(data) == 0 {
				return nil, "", nil, errors.New("empty template")
			}
			t.Template = data
		}
		label := o.template == "" && o.color == ""
		if label && predicting {
			return nil, "", nil, errors.New("local image prediction requires -color or -template")
		}
		if !label {
			if err := t.Validate(); err != nil {
				return nil, "", nil, err
			}
		}
		return skycua.LocalPolicy(func(ctx context.Context, q skycua.Request) (skycua.Plan, error) {
			target := t
			if label {
				target.Label = q.Task
			}
			return target.Locate(ctx, q)
		}), skycua.Fast, func() {}, nil
	}
	if o.provider != "skycua" {
		return nil, "", nil, errors.New("invalid computer-use provider")
	}
	if !vision {
		return nil, "", nil, errors.New("SkyCUA sends screenshots to the configured policy. Pass -vision to allow it")
	}
	if o.color != "" || o.template != "" || o.tolerance != 0 || o.minPixels != 0 {
		return nil, "", nil, errors.New("pixel match options require -provider local")
	}
	mode, err := skycua.ParseMode(o.mode)
	if err != nil {
		return nil, "", nil, err
	}
	if o.tokens < 0 || o.tokens > 16384 {
		return nil, "", nil, errors.New("max-tokens must be between 0 and 16384")
	}
	if o.slowEndpoint != "" && mode != skycua.Dual {
		return nil, "", nil, errors.New("-slow-endpoint requires dual mode")
	}
	primary, err := o.client()
	if err != nil {
		return nil, "", nil, err
	}
	if o.slowEndpoint == "" {
		return primary, mode, primary.Close, nil
	}
	slow, err := skycua.NewClient(o.slowEndpoint, skycua.ClientOptions{Token: os.Getenv("ANEWHAND_SKYCUA_SLOW_TOKEN"), JSON: o.wireJSON})
	if err != nil {
		primary.Close()
		return nil, "", nil, err
	}
	return skycua.Router{Fast: primary, Slow: slow}, mode, func() { primary.Close(); slow.Close() }, nil
}

func predict(ctx context.Context, command string, args []string, flags *flag.FlagSet, out io.Writer) error {
	var o control
	var vision bool
	var file, domain string
	o.flags(flags, command)
	if command == "predict" {
		flags.BoolVar(&vision, "vision", false, "allow the configured remote policy to receive the supplied image")
		flags.StringVar(&file, "image", "", "path to one PNG or JPEG")
		flags.StringVar(&domain, "domain", "grounding", "grounding, browser, mobile or desktop")
	}
	timeout := flags.Duration("timeout", time.Minute, "request deadline")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *timeout <= 0 {
		return errors.New("expected positive timeout")
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	if command == "ready" {
		if flags.NArg() != 0 {
			return errors.New("ready takes only endpoint options")
		}
		c, err := o.client()
		if err != nil {
			return err
		}
		defer c.Close()
		info, err := c.Ready(ctx)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(map[string]any{"ready": info["ready"], "backend": info["backend"], "modes": info["modes"]})
	}
	if file == "" || flags.NArg() > 1 || flags.NArg() == 0 && o.provider != "local" {
		return errors.New("predict requires -image and a goal, or a local target")
	}
	task := flags.Arg(0)
	if task == "" && o.provider == "local" {
		task = "Locate the selected target."
	}
	policy, mode, closePolicy, err := o.policy(vision, true)
	if err != nil {
		return err
	}
	defer closePolicy()
	data, err := readImage(file)
	if err != nil {
		return err
	}
	screenshot, err := skycua.Encoded(data)
	if err != nil {
		return err
	}
	request := skycua.NewRequest(task, domain, mode, screenshot)
	request.MaxNewTokens = o.tokens
	result, err := skycua.Predict(ctx, policy, request)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(result)
}

func (o options) run(ctx context.Context, cancel context.CancelFunc, s *anewhand.Session, task string, in io.Reader, enc *json.Encoder, log io.Writer) error {
	var incoming <-chan string
	if o.steer {
		fmt.Fprintln(log, "Enter a replacement goal, or /stop to cancel.")
		incoming = goals(ctx, in, cancel)
	}
	var check func(anewhand.Frame) bool
	if o.expect != "" {
		check = func(f anewhand.Frame) bool { return strings.Contains(f.Text, o.expect) }
	}
	if o.provider == "chat" {
		if o.mode != "" || o.endpoint != "" || o.slowEndpoint != "" || o.socket != "" || o.color != "" || o.template != "" || o.stopOnExpect || o.wireJSON || o.trace || o.platform != "" || o.tokens != 0 || o.minPixels != 0 || o.tolerance != 0 || o.steps != 32 || o.history != 9 || o.slowSteps != 0 || o.sticky != 0 {
			return errors.New("visual policy options require -provider skycua or -provider local")
		}
		plan, err := agent.Chat(os.Getenv("ANEWHAND_ENDPOINT"), os.Getenv("ANEWHAND_MODEL"), os.Getenv("ANEWHAND_API_KEY"))
		if err != nil {
			return err
		}
		result, err := agent.Run(ctx, s, task, plan, agent.Options{Vision: o.vision, Goals: incoming, Check: check})
		if err != nil {
			return err
		}
		if err = saveFrame(o.save, result.View); err != nil {
			return err
		}
		return enc.Encode(result)
	}
	if o.steps <= 0 || o.history == 0 || o.stopOnExpect && check == nil {
		return errors.New("expected positive steps, history 1..9 or -1, and -expect when using -stop-on-expect")
	}
	p, mode, closePolicy, err := o.policy(o.vision, false)
	if err != nil {
		return err
	}
	defer closePolicy()
	domain := "browser"
	if o.mobile {
		domain = "mobile"
	} else if strings.HasPrefix(o.target, "desktop:") {
		domain = "desktop"
	}
	opts := skycua.RunOptions{Domain: domain, Mode: mode, MaxSteps: o.steps, MaxOperations: o.limit, MaxNewTokens: o.tokens, FrameLimit: o.history, Platform: o.platform, Goals: incoming, Check: check, StopOnCheck: o.stopOnExpect, MaxSlow: o.slowSteps, StickySteps: o.sticky}
	if o.trace {
		trace := json.NewEncoder(log)
		opts.OnTurn = func(t skycua.Turn) { _ = trace.Encode(t) }
	}
	if check != nil {
		opts.VerifyWait = 2 * time.Second
	}
	report, err := skycua.Run(ctx, s, task, p, opts)
	if err != nil {
		return err
	}
	if err = saveFrame(o.save, report.View); err != nil {
		return err
	}
	if err = enc.Encode(report); err != nil {
		return err
	}
	if report.Terminal != "finished" {
		return fmt.Errorf("computer-use stopped at %s", report.Terminal)
	}
	return nil
}
