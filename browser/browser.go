// Package browser starts a fresh Chromium profile for one trusted page.
// The page can run scripts. Origin checks bound observations and input,
// not the network access or side effects of the page itself.
package browser

import (
	"context"
	_ "embed"
	"encoding/base64"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/anewverse/anewhand"
	cdpbrowser "github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

//go:embed observe.js
var observe string

type Config struct {
	// Supply exactly one trusted starting URL (HTTP/S) or self-contained HTML.
	URL, HTML  string
	Executable string
}

type driver struct {
	ctx                    context.Context
	closeTab, closeBrowser context.CancelFunc
	target                 string
	local                  bool
	started                bool
	startupErr             error
	last                   layout
}

const width, height = 1280, 800

func origin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Scheme != "https" && u.Scheme != "http" {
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
	d := &driver{target: c.URL, local: c.HTML != ""}
	if d.local {
		const policy = `<meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; form-action 'none'; base-uri 'none'">`
		d.target = "data:text/html;charset=utf-8;base64," + base64.StdEncoding.EncodeToString([]byte("<!doctype html>"+policy+c.HTML))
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

func (d *driver) Size() (int, int) { return width, height }
func (d *driver) Close() error     { d.closeTab(); d.closeBrowser(); return nil }

func (d *driver) check(ctx context.Context) error {
	tree, err := chromedp.Call(ctx, page.GetFrameTree, cdp.Empty{})
	if err != nil {
		return err
	}
	if tree.FrameTree != nil && tree.FrameTree.Frame != nil {
		current := tree.FrameTree.Frame.URL
		if (d.local && current == d.target) || (!d.local && origin(current) == origin(d.target)) {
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
	if err := chromedp.Do(startup, chromedp.EmulateViewport(width, height)); err != nil {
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
	if a.Action != "screenshot" {
		var before layout
		before, err = chromedp.Run(ctx, chromedp.Evaluate[layout](observe))
		if err != nil {
			return f, err
		}
		if a.Ref > 0 && !anewhand.SameControl(d.last.Elements, before.Elements, a.Ref) {
			return f, anewhand.ErrStale
		}
		if a.Action == "type" && !before.Editable {
			return f, errors.New("browser: focus a writable, non-password text field first")
		}
		if (a.Action == "type" || a.Action == "key") && !anewhand.SameFocus(d.last.Elements, before.Elements, a.Action == "type") {
			return f, anewhand.ErrStale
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
		if err := apply(ctx, a); err != nil {
			return f, err
		}
		// Give the compositor time to finish a wheel event and page handlers.
		select {
		case <-ctx.Done():
			return f, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
		if err := d.check(ctx); err != nil {
			return f, err
		}
	}
	view, err := chromedp.Run(ctx, chromedp.Evaluate[layout](observe))
	if err != nil {
		return f, err
	}
	image, err := chromedp.Call(ctx, page.CaptureScreenshot, page.CaptureScreenshotParams{Format: page.CaptureScreenshotFormatJpeg, Quality: new(int64(80))})
	if err != nil {
		return f, err
	}
	if err := d.check(ctx); err != nil {
		return f, err
	}
	d.last = view
	return anewhand.Frame{Text: view.Text, Elements: view.Elements, JPEG: image.Data}, nil
}

var keys = map[string]string{
	"Enter": kb.Enter, "Tab": kb.Tab, "Backspace": kb.Backspace, "Escape": kb.Escape, "Space": " ", "Delete": kb.Delete, "Home": kb.Home, "End": kb.End,
	"ArrowUp": kb.ArrowUp, "ArrowDown": kb.ArrowDown, "ArrowLeft": kb.ArrowLeft, "ArrowRight": kb.ArrowRight,
}

func apply(ctx context.Context, a anewhand.Action) error {
	x, y := float64(a.X), float64(a.Y)
	switch a.Action {
	case "click":
		return chromedp.Do(ctx, chromedp.MouseClickXY(x, y))
	case "double_click":
		return chromedp.Do(ctx, chromedp.MouseClickXY(x, y), chromedp.MouseClickXY(x, y, chromedp.ClickCount(2)))
	case "move":
		return chromedp.Do(ctx, chromedp.MouseEvent(chromedp.MouseMoved, x, y))
	case "drag":
		return chromedp.Do(ctx, chromedp.DragAndDropXY(x, y, float64(a.ToX), float64(a.ToY)))
	case "type":
		_, err := chromedp.Call(ctx, input.InsertText, input.InsertTextParams{Text: a.Text})
		return err
	case "scroll":
		// The generated CDP type omits zero deltas. Chrome requires
		// both fields, including zero for the stationary axis.
		wheel := cdp.Command[map[string]any, cdp.Empty]{Method: input.CommandDispatchMouseEvent}
		_, err := chromedp.Call(ctx, wheel, map[string]any{
			"type": "mouseWheel", "x": width / 2, "y": height / 2, "deltaX": a.DeltaX, "deltaY": a.DeltaY,
		})
		return err
	case "key":
		switch a.Key {
		case "Shift+Tab":
			return chromedp.Do(ctx, chromedp.KeyEvent(kb.Tab, chromedp.KeyModifiers(chromedp.ModifierShift)))
		case "Control+a":
			_, err := chromedp.Call(ctx, input.DispatchKeyEvent, input.DispatchKeyEventParams{Type: input.DispatchKeyEventTypeRawKeyDown, Key: "a", Code: "KeyA", Commands: []string{"selectAll"}})
			if err != nil {
				return err
			}
			_, err = chromedp.Call(ctx, input.DispatchKeyEvent, input.DispatchKeyEventParams{Type: input.DispatchKeyEventTypeKeyUp, Key: "a", Code: "KeyA"})
			return err
		}
		if key, ok := keys[a.Key]; ok {
			return chromedp.Do(ctx, chromedp.KeyEvent(key))
		}
	}
	return errors.New("browser: unsupported input")
}
