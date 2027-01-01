package browser

import (
	"bytes"
	"encoding/json"
	"errors"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/anewverse/anewhand"
)

func TestTargets(t *testing.T) {
	for _, c := range []Config{{}, {URL: "file:///private/doc"}, {URL: "javascript:alert(1)"}, {URL: "https://me:pass@example.org"}, {URL: "http://example.org", HTML: "both"}} {
		if s, err := Open(t.Context(), c, anewhand.Options{}); err == nil {
			s.Close()
			t.Fatal(c)
		}
	}
}

func TestChromium(t *testing.T) {
	if os.Getenv("ANEWHAND_TEST_CHROME") != "1" {
		t.Skip("set ANEWHAND_TEST_CHROME=1 to launch Chromium")
	}
	s, err := Open(t.Context(), Config{HTML: `<meta charset="utf-8">
 <input aria-label="Task"><button ondblclick="document.querySelector('output').textContent=document.querySelector('input').value">Read</button>
 <input type=password value=secret><output></output><div style="height:980px"></div>Bottom`}, anewhand.Options{AllowInput: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var f anewhand.Frame
	act := func(raw string) error {
		t.Helper()
		v, err := s.Invoke(t.Context(), []byte(strings.ReplaceAll(raw, "FRAME", f.FrameID)))
		if err == nil {
			f = v
		}
		return err
	}
	for _, op := range []string{
		`{"action":"screenshot"}`,
		`{"action":"click","ref":1,"frame":"FRAME"}`,
		`{"action":"type","text":"old","frame":"FRAME"}`,
		`{"action":"key","key":"Control+a","frame":"FRAME"}`,
		`{"action":"type","text":"中文🚲","frame":"FRAME"}`,
		`{"action":"double_click","ref":2,"frame":"FRAME"}`,
	} {
		if err := act(op); err != nil {
			t.Fatal(op, err)
		}
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(f.JPEG))
	if err != nil || cfg.Width != width || cfg.Height != height || !strings.Contains(f.Text, "中文🚲") || strings.Contains(f.Text, "old") {
		t.Fatal(f.Text, cfg, err)
	}
	raw, _ := json.Marshal(f)
	if bytes.Contains(raw, []byte("secret")) {
		t.Fatal("password leaked into JSON")
	}
	if err := act(`{"action":"click","ref":3,"frame":"FRAME"}`); err != nil {
		t.Fatal(err)
	}
	if err := act(`{"action":"type","text":"x","frame":"FRAME"}`); err == nil || errors.Is(err, anewhand.ErrUncertain) {
		t.Fatal("password guard", err)
	}
	if err := act(`{"action":"screenshot"}`); err != nil {
		t.Fatal(err)
	}
	if err := act(`{"action":"scroll","delta_y":700,"frame":"FRAME"}`); err != nil || !strings.Contains(f.Text, "Bottom") {
		t.Fatal(f.Text, err)
	}
}

func TestOriginChange(t *testing.T) {
	if os.Getenv("ANEWHAND_TEST_CHROME") != "1" {
		t.Skip("set ANEWHAND_TEST_CHROME=1 to launch Chromium")
	}
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("other")) }))
	defer other.Close()
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`<a href="` + other.URL + `">Go</a>`)) }))
	defer page.Close()
	s, err := Open(t.Context(), Config{URL: page.URL}, anewhand.Options{AllowInput: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	v, err := s.Invoke(t.Context(), []byte(`{"action":"screenshot"}`))
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Invoke(t.Context(), []byte(`{"action":"click","ref":1,"frame":"`+v.FrameID+`"}`))
	if !errors.Is(err, anewhand.ErrUncertain) {
		t.Fatal("expected uncertain input on navigation", err)
	}
	if _, err = s.Invoke(t.Context(), []byte(`{"action":"screenshot"}`)); err == nil {
		t.Fatal("exposed another origin")
	}
}

func TestPointerMovement(t *testing.T) {
	if os.Getenv("ANEWHAND_TEST_CHROME") != "1" {
		t.Skip("set ANEWHAND_TEST_CHROME=1 to launch Chromium")
	}
	s, err := Open(t.Context(), Config{HTML: `<button style="position:absolute;top:60px;left:60px;width:80px;height:80px" onmouseenter="document.querySelector('output').textContent='hovered'">Handle</button>
 <output>idle</output>
 <script>
 let dragging = false
 document.querySelector("button").onmousedown = () => dragging=true
 document.onmousemove = e => { if (dragging && e.buttons===1 && e.clientX>200) document.querySelector("output").textContent="dragging" }
 document.onmouseup = e => {
   const result=document.querySelector("output")
   if (e.clientX===300 && e.clientY===100 && result.textContent==="dragging") result.textContent="dropped"
 }
 </script>`}, anewhand.Options{AllowInput: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var frame string
	for _, step := range []struct{ op, want string }{
		{`{"action":"screenshot"}`, "idle"},
		{`{"action":"move","frame":"FRAME","ref":1}`, "hovered"},
		{`{"action":"drag","frame":"FRAME","ref":1,"to_x":300,"to_y":100}`, "dropped"},
	} {
		v, err := s.Invoke(t.Context(), []byte(strings.ReplaceAll(step.op, "FRAME", frame)))
		if err != nil {
			t.Fatal(step.op, err)
		}
		f := v
		if !strings.Contains(f.Text, step.want) {
			t.Fatal(step.op, f.Text)
		}
		frame = f.FrameID
	}
}

func TestChromiumAccessibleNames(t *testing.T) {
	if os.Getenv("ANEWHAND_TEST_CHROME") != "1" {
		t.Skip("requires Chromium")
	}
	s, err := Open(t.Context(), Config{HTML: `<span id="a">Title</span><input aria-labelledby="a"><input aria-label="Other">
 <button role="switch" aria-checked="false">Switch</button>`}, anewhand.Options{AllowInput: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	f, err := s.Observe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	f, err = s.Click(t.Context(), f, "Title")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Elements) != 3 || f.Elements[2].Checked == nil || *f.Elements[2].Checked {
		t.Fatal(f.Elements)
	}
}
