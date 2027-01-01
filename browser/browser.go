// Package browser starts a fresh Chromium profile for one trusted page.
// The page can run scripts. Origin checks bound observations and input,
// not the network access or side effects of the page itself.
package browser

import (
	"context"
	_ "embed"
	"encoding/base64"
	"errors"
	"maps"
	"math"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/anewverse/anewhand"
	cdpbrowser "github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

//go:embed observe.js
var observe string

type Config struct {
	// Supply exactly one trusted starting URL (HTTP/S) or self-contained HTML.
	URL, HTML     string
	Executable    string
	Width, Height int
	// Visible opens a muted, isolated Chrome window instead of headless mode.
	Visible bool
	// Mobile enables portrait touch emulation. Registered web apps may be
	// opened only by an exact host-supplied name.
	Mobile bool
	Apps   map[string]string
}

type driver struct {
	ctx                        context.Context
	closeTab, closeBrowser     context.CancelFunc
	target                     string
	local                      bool
	started                    bool
	startupErr                 error
	last                       layout
	w, h                       int
	mobile, realtime, extended bool
	apps                       map[string]string
	site                       string
	scale                      float64
	anewhand.Held
	x, y      int
	clipboard string
	selection *selection
}

const width, height = 1280, 800

func origin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || strings.ContainsAny(raw, "\\ \r\n\t") || u.Hostname() == "" || u.User != nil || u.Scheme != "https" && u.Scheme != "http" {
		return ""
	}
	return u.Scheme + "://" + strings.ToLower(u.Host)
}

// Open starts Chromium lazily on the first authorized observation.
// The supplied context governs the lifetime of the browser.
func Open(ctx context.Context, c Config, o anewhand.Options) (*anewhand.Session, error) {
	if (c.URL == "") == (c.HTML == "") || c.URL != "" && origin(c.URL) == "" || len(c.HTML) > 2<<20 {
		return nil, errors.New("browser: supply one HTTP(S) URL without credentials or trusted HTML up to 2 MiB")
	}
	opts := append(chromedp.DefaultExecAllocatorOptions[:], chromedp.Flag("no-sandbox", false), chromedp.Flag("disable-popup-blocking", false), chromedp.StartTimeout(12*time.Second))
	if c.Executable != "" {
		opts = append(opts, chromedp.ExecPath(c.Executable))
	}
	if c.Width == 0 && c.Height == 0 {
		c.Width, c.Height = width, height
		if c.Mobile {
			c.Width, c.Height = 390, 844
		}
	}
	if c.Width < 64 || c.Height < 64 || c.Width > 8192 || c.Height > 8192 || c.Width*c.Height > 1<<24 {
		return nil, errors.New("browser: invalid viewport size")
	}
	if c.Visible {
		opts = append(opts, chromedp.VisibleWindow, chromedp.Flag("start-maximized", false),
			chromedp.Flag("mute-audio", true), chromedp.Flag("disable-extensions", true),
			chromedp.WindowSize(c.Width, c.Height+100))
	}
	for name, raw := range c.Apps {
		if c.HTML != "" || name == "" || len(name) > 128 || origin(raw) == "" {
			return nil, errors.New("browser: apps require an initial URL and named HTTP(S) targets")
		}
	}
	d := &driver{target: c.URL, local: c.HTML != "", w: c.Width, h: c.Height, mobile: c.Mobile, realtime: o.Realtime, extended: o.ExtendedInput, apps: maps.Clone(c.Apps), site: origin(c.URL)}
	if d.local {
		const policy = `<meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; form-action 'none'; base-uri 'none'">`
		d.target = "data:text/html;charset=utf-8;base64," + base64.StdEncoding.EncodeToString([]byte("<!doctype html>"+policy+`<meta name="viewport" content="width=device-width, initial-scale=1">`+c.HTML))
		opts = append(opts, chromedp.Flag("host-resolver-rules", "MAP * ~NOTFOUND"), chromedp.Flag("proxy-server", "http://127.0.0.1:0"), chromedp.Flag("proxy-bypass-list", "<-loopback>"))
	}
	alloc, cancel := chromedp.NewExecAllocator(ctx, opts...)
	d.closeBrowser = cancel
	d.ctx, d.closeTab = chromedp.NewContext(alloc)
	s, err := anewhand.New(d, o)
	if err != nil {
		d.Close()
		return nil, err
	}
	return s, nil
}

func (d *driver) Size() (int, int) { return d.w, d.h }
func (d *driver) Close() error {
	_, err := d.ReleaseInputs()
	d.closeTab()
	d.closeBrowser()
	return err
}

func (d *driver) check(ctx context.Context) error {
	tree, err := chromedp.Call(ctx, page.GetFrameTree, cdp.Empty{})
	if err != nil {
		return err
	}
	if tree.FrameTree != nil && tree.FrameTree.Frame != nil {
		current := tree.FrameTree.Frame.URL
		if (d.local && current == d.target) || (!d.local && origin(current) == d.site) {
			return nil
		}
	}
	return errors.New("browser: page left the selected target")
}

func (d *driver) start(ctx context.Context) error {
	// The first chromedp call owns the process lifetime. A canceled startup
	// must close this session, never rerun navigation on the next observation.
	startup, stop := context.WithCancel(d.ctx)
	interrupt := context.AfterFunc(ctx, stop)
	defer interrupt()
	var viewport []chromedp.EmulateViewportOption
	if d.mobile {
		viewport = []chromedp.EmulateViewportOption{chromedp.EmulateMobile, chromedp.EmulateTouch, chromedp.EmulatePortrait}
	}
	if err := chromedp.Do(startup, chromedp.EmulateViewport(int64(d.w), int64(d.h), viewport...)); err != nil {
		stop()
		return err
	}
	if _, err := chromedp.CallBrowser(startup, cdpbrowser.SetDownloadBehavior, cdpbrowser.SetDownloadBehaviorParams{Behavior: cdpbrowser.SetDownloadBehaviorBehaviorDeny}); err != nil {
		stop()
		return err
	}
	if err := chromedp.Do(startup, chromedp.Navigate(d.target)); err != nil {
		stop()
		return err
	}
	return nil
}

type layout struct {
	Text     string             `json:"text"`
	Elements []anewhand.Element `json:"elements"`
	Editable bool               `json:"editable"`
}

func (d *driver) observe(ctx context.Context) (layout, error) {
	v, err := chromedp.Run(ctx, chromedp.Evaluate[layout](observe))
	if err != nil || !d.mobile {
		return v, err
	}
	metrics, err := chromedp.Call(ctx, page.GetLayoutMetrics, cdp.Empty{})
	if err != nil {
		return layout{}, err
	}
	port := metrics.CSSVisualViewport
	if port == nil || port.Scale <= 0 {
		return layout{}, errors.New("browser: missing visual viewport")
	}
	d.scale = port.Scale
	kept := v.Elements[:0]
	for _, e := range v.Elements {
		e.X = int(math.Floor((float64(e.X) - port.OffsetX) * port.Scale))
		e.Y = int(math.Floor((float64(e.Y) - port.OffsetY) * port.Scale))
		if e.X >= 0 && e.Y >= 0 && e.X < d.w && e.Y < d.h {
			kept = append(kept, e)
		}
	}
	v.Elements = kept
	return v, nil
}

func (d *driver) css(x, y int) (float64, float64) {
	if d.mobile && d.scale > 0 {
		return float64(x) / d.scale, float64(y) / d.scale
	}
	return float64(x), float64(y)
}

func (d *driver) Perform(call context.Context, a anewhand.Action) (result anewhand.Frame, err error) {
	var f anewhand.Frame
	if !d.started {
		d.started = true
		d.startupErr = d.start(call)
	}
	if d.startupErr != nil {
		return f, d.startupErr
	}
	ctx, cancel := context.WithCancel(d.ctx)
	defer cancel()
	stop := context.AfterFunc(call, cancel)
	defer stop()
	if err := d.check(ctx); err != nil {
		return f, err
	}
	if a.Action == "screenshot" {
		d.selection = nil
	} else {
		var before layout
		keyboard := slices.Contains([]string{"type", "key", "key_down", "hotkey"}, a.Action)
		if a.Ref != 0 || keyboard {
			before, err = d.observe(ctx)
			if err != nil {
				return f, err
			}
		}
		if a.Ref > 0 && !anewhand.SameControl(d.last.Elements, before.Elements, a.Ref) {
			return f, anewhand.ErrStale
		}
		paste := a.Action == "hotkey" && (a.Key == "Control+v" || a.Key == "Meta+v")
		if (a.Action == "type" || paste) && !before.Editable {
			return f, errors.New("browser: focus a writable, non-password text field first")
		}
		if keyboard && !anewhand.SameFocus(d.last.Elements, before.Elements, a.Action == "type" || paste) {
			return f, anewhand.ErrStale
		}
		if err := d.prepare(ctx, a); err != nil {
			return f, err
		}
		if err := d.check(ctx); err != nil {
			return f, err
		}
		// Once dispatch begins, a transport error or a failed observation
		// cannot prove that input was not delivered. Stop automatic replay.
		defer func() {
			if err != nil {
				err = errors.Join(anewhand.ErrUncertain, err)
			}
		}()
		if f.Feedback, err = d.apply(ctx, a); err != nil {
			return f, err
		}
		// In low-latency mode the screenshot synchronizes with the compositor.
		// Wheel events still need a frame to reach the renderer.
		if !d.realtime || a.Action == "scroll" || a.Action == "swipe" {
			settle := 100 * time.Millisecond
			if d.realtime {
				settle = 32 * time.Millisecond
			}
			if err := pause(ctx, settle); err != nil {
				return f, err
			}
		}
		if err := d.check(ctx); err != nil {
			return f, err
		}
	}
	view, err := d.observe(ctx)
	if err != nil {
		return f, err
	}
	image, err := chromedp.Call(ctx, page.CaptureScreenshot, page.CaptureScreenshotParams{Format: page.CaptureScreenshotFormatJpeg, Quality: new(int64(80)), OptimizeForSpeed: new(d.realtime)})
	if err != nil {
		return f, err
	}
	if err := d.check(ctx); err != nil {
		return f, err
	}
	d.last = view
	return anewhand.Frame{Text: view.Text, Elements: view.Elements, JPEG: image.Data, Feedback: f.Feedback}, nil
}
