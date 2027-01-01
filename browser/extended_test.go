package browser

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/anewverse/anewhand"
)

func requireChrome(t *testing.T) {
	t.Helper()
	if os.Getenv("ANEWHAND_TEST_CHROME") != "1" {
		t.Skip("set ANEWHAND_TEST_CHROME=1")
	}
}

type device struct {
	t       *testing.T
	session *anewhand.Session
	view    anewhand.Frame
}

func openDevice(t *testing.T, c Config) *device {
	t.Helper()
	requireChrome(t)
	s, err := Open(t.Context(), c, anewhand.Options{AllowInput: true, ExtendedInput: true, Realtime: true, MaxActions: 64})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	f, err := s.Observe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return &device{t, s, f}
}
func (d *device) do(action string, args ...any) anewhand.Frame {
	d.t.Helper()
	op := map[string]any{"action": action}
	if action != "screenshot" {
		op["frame"] = d.view.FrameID
	}
	for i := 0; i < len(args); i += 2 {
		op[args[i].(string)] = args[i+1]
	}
	raw, _ := json.Marshal(op)
	f, err := d.session.Invoke(d.t.Context(), raw)
	if err != nil {
		d.t.Fatalf("%s: %v (view=%s)", raw, err, d.view.Text)
	}
	d.view = f
	return f
}

func TestExtendedBrowser(t *testing.T) {
	d := openDevice(t, Config{HTML: `
 <select aria-label="choose" onchange="document.querySelector('output').textContent=this.value">
 <option value="f">First</option><option disabled>Bad</option><option value="s">Second</option>
 </select>
 <input aria-label="title" oninput="document.querySelector('output').textContent=this.value">
 <button id="b">Gesture</button>
 <output>empty</output>
 <script>
 let out=document.querySelector('output'), btn=document.getElementById('b')
 btn.oncontextmenu=e=>{e.preventDefault();out.textContent='right'}
 btn.onauxclick=e=>{if(e.button===1)out.textContent='middle'}
 btn.onclick=e=>{out.textContent='count'+e.detail}
 btn.onmousedown=e=>{if(e.shiftKey)out.textContent='shifted'}
 document.onkeydown=e=>{if(e.key==='ArrowLeft')out.textContent='left down'}
 document.onkeyup=e=>{if(e.key==='ArrowLeft')out.textContent='left up'}
 </script>`})
	f := d.do("click", "ref", 1)
	if !strings.Contains(f.Feedback, "2. Second") {
		t.Fatal("options", f.Feedback)
	}
	f = d.do("select_option", "index", 2)
	if f.Feedback != "Selected: Second" || !strings.HasSuffix(f.Text, "s") {
		t.Fatal("select receipt", f.Feedback, f.Text)
	}
	d.do("click", "ref", 2)
	d.do("copy", "text", "你好🏁")
	if f = d.do("hotkey", "key", "ctrl+v"); !strings.Contains(f.Text, "你好🏁") {
		t.Fatal(f.Text)
	}
	d.do("hotkey", "key", "ctrl+a")
	d.do("type", "text", "edited")
	if !strings.HasSuffix(d.view.Text, "edited") {
		t.Fatal(d.view.Text)
	}
	for _, pair := range [][2]string{{"right_click", "right"}, {"middle_click", "middle"}, {"triple_click", "count3"}} {
		if f = d.do(pair[0], "ref", 3); !strings.HasSuffix(f.Text, pair[1]) {
			t.Fatal(pair, f.Text)
		}
	}
	d.do("key_down", "key", "Shift")
	if f = d.do("mouse_down", "ref", 3); !strings.HasSuffix(f.Text, "shifted") {
		t.Fatal(f.Text)
	}
	d.do("mouse_up", "ref", 3)
	d.do("key_up", "key", "Shift")
	if f = d.do("key_down", "key", "left"); !strings.HasSuffix(f.Text, "left down") {
		t.Fatal(f.Text)
	}
	if err := d.session.ReleaseInputs(); err != nil {
		t.Fatal(err)
	}
	if f = d.do("screenshot"); !strings.HasSuffix(f.Text, "left up") {
		t.Fatal(f.Text)
	}
	start := time.Now()
	d.do("long_press", "ref", 3, "duration_ms", 55)
	if time.Since(start) < 55*time.Millisecond {
		t.Fatal("released early")
	}
}

func TestMobileTouch(t *testing.T) {
	d := openDevice(t, Config{Mobile: true, HTML: `<button ontouchstart="document.querySelector('output').textContent='touched'">Tap</button>
 <input aria-label="Title"><output></output><div style="height:2000px"></div>
 <script>document.onscroll=()=>document.querySelector('output').textContent='moved'</script>`})
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(d.view.JPEG))
	if err != nil || cfg.Width != 390 || cfg.Height != 844 {
		t.Fatal(cfg, err)
	}
	if f := d.do("click", "ref", 1); !strings.Contains(f.Text, "touched") {
		t.Fatal(f.Text)
	}
	d.do("click", "ref", 2)
	d.do("type", "text", "触屏")
	f := d.do("swipe", "x", 150, "y", 630, "to_x", 150, "to_y", 210, "duration_ms", 130)
	if strings.Contains(f.Text, "Tap") {
		t.Fatal(f.Text)
	}
}

// Without a viewport meta tag, Chrome may lay a desktop page out at ~980
// CSS px even though the screenshot is only 390 px wide.
func TestMobileScaledLayout(t *testing.T) {
	requireChrome(t)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<!doctype html><button style="position:absolute;left:715px;top:385px;width:180px;height:110px" ontouchstart="this.textContent='Reached'">Find</button>`)
	}))
	defer site.Close()
	d := openDevice(t, Config{URL: site.URL, Mobile: true})
	if len(d.view.Elements) != 1 || d.view.Elements[0].X > 380 || d.view.Elements[0].X < 290 {
		t.Fatal("unexpected scaled position", d.view.Elements)
	}
	f := d.do("click", "ref", 1)
	if !strings.Contains(f.Text, "Reached") {
		t.Fatal("missed scaled button", d.view.Elements)
	}
}

func TestChangedSelectDoesNotApply(t *testing.T) {
	d := openDevice(t, Config{HTML: `<select style="width:180px;height:40px"><option>First</option><option>Second</option></select>`})
	v := d.view.Elements[0]
	f := d.do("click", "x", v.X+70, "y", v.Y+1)
	if !strings.Contains(f.Feedback, "Second") {
		t.Fatal("off-center select", f.Feedback)
	}
	f = d.do("screenshot")
	cmd, _ := json.Marshal(map[string]any{"action": "select_option", "frame": f.FrameID, "index": 1})
	if _, err := d.session.Invoke(t.Context(), cmd); err == nil || errors.Is(err, anewhand.ErrUncertain) {
		t.Fatal("stale menu", err)
	}
}

func TestNavigationScope(t *testing.T) {
	requireChrome(t)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "page "+r.URL.Path) }))
	defer site.Close()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "registered") }))
	defer other.Close()
	d := openDevice(t, Config{URL: site.URL + "/home", Apps: map[string]string{"Docs": other.URL}})
	args, _ := json.Marshal(map[string]string{"action": "launch", "frame": d.view.FrameID, "url": other.URL})
	if _, err := d.session.Invoke(t.Context(), args); err == nil || errors.Is(err, anewhand.ErrUncertain) {
		t.Fatal("cross-origin launch", err)
	}
	d.do("launch", "url", site.URL+"/next")
	if f := d.do("get_url"); f.Feedback != site.URL+"/next" {
		t.Fatal(f.Feedback)
	}
	if f := d.do("navigate_back"); !strings.Contains(f.Text, "/home") {
		t.Fatal(f.Text)
	}
	if f := d.do("open_app", "app", "Docs"); !strings.Contains(f.Text, "registered") {
		t.Fatal(f.Text)
	}
	if f := d.do("navigate_home"); !strings.Contains(f.Text, "/home") {
		t.Fatal(f.Text)
	}
}

func TestPhysicalKeys(t *testing.T) {
	d := openDevice(t, Config{HTML: `<output>ready</output>
 <script>document.onkeydown=e=>{document.querySelector('output').textContent=[e.code,e.location,e.shiftKey].join(' ');e.preventDefault()}</script>`})
	for _, tc := range []struct{ action, key, expect string }{
		{"key_down", "ShiftRight", "ShiftRight 2 true"},
		{"key_down", "w", "KeyW 0 true"},
		{"key_up", "w", ""},
		{"key_up", "ShiftRight", ""},
		{"key_down", "ShiftLeft", "ShiftLeft 1 true"},
		{"key_up", "ShiftLeft", ""},
		{"hotkey", "numpad1", "Numpad1 3 false"},
		{"hotkey", "NumpadAdd", "NumpadAdd 3 false"},
		{"hotkey", "Page+Down", "PageDown 0 false"},
	} {
		f := d.do(tc.action, "key", tc.key)
		if tc.expect != "" && f.Text != tc.expect {
			t.Errorf("%s %s got %q, want %q", tc.action, tc.key, f.Text, tc.expect)
		}
	}
}
