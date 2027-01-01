package main

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/anewverse/anewhand"
	"github.com/anewverse/anewhand/agent"
	"github.com/anewverse/anewhand/browser"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

//go:embed demo.html
var demoPage string

const usage = `AnewHand • one browser page or one macOS window

  anewhand demo [-save result.jpg]        run and verify the offline practice task
  anewhand status                         inspect desktop permissions without prompting
  anewhand observe [-target demo]         capture a single observation
  anewhand session [-input]               keep a JSON Lines session on stdin/stdout
  anewhand mcp [-input] [-port N]         expose computer_use over stdio or loopback HTTP
  anewhand run [-input] [-steer] "goal"   use ANEWHAND_ENDPOINT, ANEWHAND_MODEL and optional ANEWHAND_API_KEY

Use "anewhand <command> -h" for options. The demo command is confined to the practice page.
`

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := execute(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type options struct {
	target, save, expect string
	input, vision, steer bool
	limit                int
	delay, timeout       time.Duration
}

func execute(ctx context.Context, args []string, in io.Reader, out, log io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		_, err := io.WriteString(out, usage)
		return err
	}
	command := args[0]
	var o options
	var port int
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(log)
	switch command {
	case "status":
		if len(args) != 1 {
			return errors.New("status takes no arguments")
		}
		return json.NewEncoder(out).Encode(anewhand.DesktopStatus())
	case "run":
		flags.BoolVar(&o.steer, "steer", false, "replace goal from stdin, one line at a time. /stop cancels")
		flags.StringVar(&o.expect, "expect", "", "require this exact substring in observed text on completion")
	case "mcp":
		flags.IntVar(&port, "port", 0, "serve Streamable HTTP on 127.0.0.1 instead of stdio (requires anewloop_mcp_token)")
	case "observe", "session", "demo":
	default:
		return errors.New(usage)
	}
	if command != "demo" {
		flags.StringVar(&o.target, "target", "demo", "demo, trusted HTTP(S) URL, or desktop:bundle.id")
		flags.DurationVar(&o.delay, "delay", 0, "time to switch focus before binding a desktop window")
	} else {
		o.target = "demo"
		o.input = true
	}
	if command == "run" || command == "session" || command == "mcp" {
		flags.BoolVar(&o.input, "input", false, "allow keyboard and pointer events on the selected target")
		flags.IntVar(&o.limit, "limit", 32, "maximum calls including observations")
	}
	if command == "run" || command == "mcp" {
		flags.BoolVar(&o.vision, "vision", false, "include current JPEG in model or MCP results")
	} else if command != "session" {
		flags.StringVar(&o.save, "save", "", "write the final JPEG to a new file")
	}
	flags.DurationVar(&o.timeout, "timeout", 5*time.Minute, "whole session timeout")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if (command == "run" && flags.NArg() != 1) || (command != "run" && flags.NArg() != 0) {
		return errors.New(usage)
	}
	if o.timeout <= 0 || o.delay < 0 || (o.limit <= 0 && command != "demo" && command != "observe") {
		return errors.New("invalid timeout, delay or action limit")
	}
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()
	s, err := o.open(ctx, log)
	if err != nil {
		return err
	}
	defer s.Close()
	enc := json.NewEncoder(out)
	var f anewhand.Frame
	switch command {
	case "mcp":
		srv := server(s, o.vision)
		if port != 0 {
			return serveLocal(ctx, srv, port, os.Getenv("anewloop_mcp_token"), log)
		}
		return srv.Run(ctx, &mcp.StdioTransport{})
	case "session":
		return stream(ctx, in, enc, s)
	case "run":
		plan, err := agent.Chat(os.Getenv("ANEWHAND_ENDPOINT"), os.Getenv("ANEWHAND_MODEL"), os.Getenv("ANEWHAND_API_KEY"))
		if err != nil {
			return err
		}
		opts := agent.Options{Vision: o.vision}
		if o.steer {
			fmt.Fprintln(log, "Enter a replacement goal, or /stop to cancel.")
			opts.Goals = goals(ctx, in, cancel)
		}
		if o.expect != "" {
			opts.Check = func(f anewhand.Frame) bool { return strings.Contains(f.Text, o.expect) }
		}
		result, err := agent.Run(ctx, s, flags.Arg(0), plan, opts)
		if err != nil {
			return err
		}
		return enc.Encode(result)
	case "demo":
		f, err = demo(ctx, s)
	case "observe":
		f, err = s.Observe(ctx)
	}
	if err != nil {
		return err
	}
	if o.save != "" {
		file, err := os.OpenFile(o.save, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		_, err = file.Write(f.JPEG)
		if err = errors.Join(err, file.Close()); err != nil {
			return err
		}
	}
	return enc.Encode(f)
}

func (o options) open(ctx context.Context, log io.Writer) (*anewhand.Session, error) {
	label := o.target
	if u, err := url.Parse(label); err == nil && u.Host != "" {
		label = u.Host
	}
	opts := anewhand.Options{AllowInput: o.input, MaxActions: o.limit, Authorize: func(ctx context.Context, a anewhand.Action) error {
		detail := ""
		switch a.Action {
		case "click", "double_click", "move", "drag":
			detail = fmt.Sprintf(" (%d,%d)", a.X, a.Y)
		case "key":
			detail = " " + a.Key
		}
		fmt.Fprintf(log, "[%q] %s%s\n", label, a.Action, detail)
		return ctx.Err()
	}}
	if bundle, ok := strings.CutPrefix(o.target, "desktop:"); ok {
		if o.delay > 0 {
			fmt.Fprintf(log, "Focus %q within %s\n", bundle, o.delay)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(o.delay):
			}
		}
		return anewhand.OpenDesktop(bundle, opts)
	}
	cfg := browser.Config{URL: o.target}
	if o.target == "demo" {
		cfg = browser.Config{HTML: demoPage}
	}
	return browser.Open(ctx, cfg, opts)
}

func demo(ctx context.Context, s *anewhand.Session) (anewhand.Frame, error) {
	f, err := s.Observe(ctx)
	if err != nil {
		return f, err
	}
	f, err = s.Click(ctx, f, "任务名称")
	if err != nil {
		return f, err
	}
	f, err = s.Type(ctx, f, "检查日报")
	if err != nil {
		return f, err
	}
	f, err = s.Click(ctx, f, "需要复核")
	if err != nil {
		return f, err
	}
	f, err = s.Click(ctx, f, "创建")
	if err != nil {
		return f, err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return s.WaitFor(ctx, func(f anewhand.Frame) bool {
		return strings.Contains(f.Text, "已创建：检查日报（待复核）")
	})
}

func goals(ctx context.Context, in io.Reader, cancel context.CancelFunc) <-chan string {
	ch := make(chan string, 1)
	go func() {
		defer close(ch)
		lines := bufio.NewScanner(in)
		for lines.Scan() {
			line := strings.TrimSpace(lines.Text())
			if line == "/stop" {
				cancel()
				return
			}
			if line == "" {
				continue
			}
			// Coalesce rapid edits so /stop is never stuck behind a slow input.
			select {
			case <-ch:
			default:
			}
			select {
			case <-ctx.Done():
				return
			case ch <- line:
			}
		}
		if lines.Err() != nil {
			cancel()
		}
	}()
	return ch
}
