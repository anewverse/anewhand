package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/anewverse/anewhand"
	"github.com/anewverse/anewhand/skycua"
)

func TestVisualFlagsAndConsent(t *testing.T) {
	for _, args := range [][]string{
		{"run", "-provider", "skycua", "goal"},
		{"run", "-provider", "skycua", "-vision", "-mode", "unknown", "goal"},
		{"run", "-provider", "unknown", "goal"},
		{"run", "-provider", "local", "-endpoint", "https://example.org", "goal"},
		{"run", "-provider", "local", "-color", "no", "goal"},
		{"run", "-provider", "local", "-history", "10", "goal"},
		{"predict", "-image", "example.png", "goal"},
		{"predict", "-provider", "local", "-image", "example.png"},
		{"session", "-extended"}, {"session", "-app", "example=https://host"},
		{"session", "-input", "-extended", "-app", "untrusted"},
		{"observe", "-width", "400"}, {"observe", "-mobile", "-target", "desktop:target"},
	} {
		if err := execute(t.Context(), args, strings.NewReader(""), io.Discard, io.Discard); err == nil {
			t.Fatal(args)
		}
	}
}
func TestPredictLocal(t *testing.T) {
	m := image.NewRGBA(image.Rect(0, 0, 300, 160))
	draw.Draw(m, m.Bounds(), image.Black, image.Point{}, draw.Src)
	draw.Draw(m, image.Rect(45, 70, 66, 91), image.NewUniform(color.RGBA{255, 51, 102, 255}), image.Point{}, draw.Src)
	var img bytes.Buffer
	if err := png.Encode(&img, m); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "shot.png")
	if err := os.WriteFile(file, img.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := execute(t.Context(), []string{"predict", "-provider", "local", "-image", file, "-color", "ff3366"}, strings.NewReader(""), &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	var pred skycua.Prediction
	if json.Unmarshal(out.Bytes(), &pred) != nil || pred.Pixel == nil || *pred.Pixel != [2]int{55, 80} {
		t.Fatal(out.String())
	}
}
func TestGoLocalChrome(t *testing.T) {
	if os.Getenv("ANEWHAND_TEST_CHROME") != "1" {
		t.Skip("requires Chrome")
	}
	for _, extra := range [][]string{nil, {"-color", "116455", "-min-pixels", "3500", "-realtime"}} {
		var out bytes.Buffer
		save := filepath.Join(t.TempDir(), "shot.jpg")
		args := append([]string{"run", "-provider", "local", "-input", "-expect", "请输入名称", "-save", save}, extra...)
		err := execute(t.Context(), append(args, "创建"), strings.NewReader(""), &out, io.Discard)
		var result skycua.Report
		if err != nil || json.Unmarshal(out.Bytes(), &result) != nil || !result.Verified || result.Operations > 8 || result.Steps != 2 {
			t.Fatal(err, out.String())
		}
		if img, err := os.ReadFile(save); err != nil || len(img) < 200 {
			t.Fatal(err)
		}
	}
}

// Use an actual loopback HTTP exchange with an in-process Go decision fixture.
// The endpoint gets only screenshots, never labels from the local control tree.
func TestSkyCUAChrome(t *testing.T) {
	if os.Getenv("ANEWHAND_TEST_CHROME") != "1" {
		t.Skip("requires loopback HTTP and Chrome")
	}
	for _, mobile := range []bool{false, true} {
		t.Run(fmt.Sprintf("mobile=%t", mobile), func(t *testing.T) {
			var received atomic.Int32
			site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				fmt.Fprint(w, `<!doctype html><meta name="viewport" content="width=device-width,initial-scale=1">`)
				if r.URL.Path == "/receipt" {
					if r.URL.Query().Get("item") == "本地回执" {
						received.Add(1)
						fmt.Fprint(w, "Success-219")
					}
					return
				}
				fmt.Fprint(w, `<form action="/receipt"><input name="item" style="display:block;width:220px;height:48px;background:#45c8f4;border:0" value="old"><button style="margin-top:40px;width:160px;height:52px;background:#f16521;border:0">Submit</button></form>`)
			}))
			defer site.Close()
			var fastCount, slowCount atomic.Int32
			fast := skycua.PolicyFunc(func(ctx context.Context, q skycua.Request) (skycua.Result, error) {
				fastCount.Add(1)
				if len(q.View.Elements) != 0 || q.View.Text != "" || q.Mode != skycua.Fast || !slices.Contains(q.Capabilities, "key_down") || mobile != (q.Domain == "mobile") {
					t.Error("bad fast request")
				}
				r := skycua.Result{ID: q.ID, Version: 1, Status: "ok", Route: skycua.Route{Accepted: "fast", Attempted: []string{"fast"}, Uncertainty: new(.95)}}
				if q.Step == 0 {
					r.Plan = skycua.Plan{Actions: []skycua.Action{{Kind: "screenshot"}}}
				} else {
					r.Plan = skycua.Plan{Terminal: "finished"}
				}
				return r, nil
			})
			slow := skycua.LocalPolicy(func(ctx context.Context, q skycua.Request) (skycua.Plan, error) {
				slowCount.Add(1)
				if q.Mode != skycua.Native || q.Step != len(q.History) || len(q.Frames) != q.Step {
					return skycua.Plan{}, errors.New("invalid history")
				}
				if q.Step > 0 {
					if q.History[0].NativeResponse != "private native reply" || q.Context["slow_plan_handoff"] != false {
						t.Error("lost history or wrong verification")
					}
					return skycua.Plan{Terminal: "finished"}, nil
				}
				field, err := (skycua.Target{Color: "45c8f4"}).Find(ctx, q)
				if err != nil {
					t.Error(err)
					return skycua.Plan{}, err
				}
				button, err := (skycua.Target{Color: "f16521"}).Find(ctx, q)
				if err != nil {
					t.Error(err)
					return skycua.Plan{}, err
				}
				return skycua.Plan{RawText: "private native reply", Actions: []skycua.Action{field, {Kind: "type", Clear: true, Text: "本地回执"}, button}}, nil
			})
			h, err := skycua.Handler(skycua.Router{Fast: fast, Slow: slow}, skycua.ServerOptions{Backend: "go-visual-test", Token: "test-token"})
			if err != nil {
				t.Fatal(err)
			}
			model := httptest.NewServer(h)
			defer model.Close()
			t.Setenv("ANEWHAND_SKYCUA_ENDPOINT", model.URL)
			t.Setenv("ANEWHAND_SKYCUA_TOKEN", "test-token")
			var out, trace bytes.Buffer
			if err := execute(t.Context(), []string{"ready"}, strings.NewReader(""), &out, &trace); err != nil || !strings.Contains(out.String(), "go-visual-test") {
				t.Fatal(err, out.String())
			}
			out.Reset()
			args := []string{"run", "-provider", "skycua", "-input", "-vision", "-extended", "-trace", "-slow-steps", "2", "-expect", "Success-219", "-target", site.URL}
			if mobile {
				args = append(args, "-mobile", "-wire-json")
			}
			err = execute(t.Context(), append(args, "fill out the form"), strings.NewReader(""), &out, &trace)
			var result skycua.Report
			if err != nil || json.Unmarshal(out.Bytes(), &result) != nil || !result.Verified || result.SlowTurns != 2 || result.Operations != 5 || result.Steps != 2 || fastCount.Load() != 2 || slowCount.Load() != 2 || received.Load() != 1 {
				t.Fatal(err, out.String(), trace.String(), fastCount.Load(), slowCount.Load(), received.Load())
			}
			if !strings.Contains(trace.String(), "verify_finish") || !strings.Contains(trace.String(), "uncertainty") || strings.Contains(out.String()+trace.String(), "private native reply") || strings.Contains(trace.String(), "本地回执") {
				t.Fatal(trace.String())
			}
		})
	}
}

func TestRegisteredApps(t *testing.T) {
	var o options
	if err := o.registerApp("Docs=https://example.com/a?key=b"); err != nil {
		t.Fatal(err)
	}
	if err := o.registerApp("Docs=https://elsewhere.invalid/"); err == nil {
		t.Fatal("duplicate allowed")
	}
	if err := saveFrame(filepath.Join(t.TempDir(), "preview.jpg"), anewhand.Frame{JPEG: []byte("private")}); err != nil {
		t.Fatal(err)
	}
}

func TestOfflineBenchmarkChrome(t *testing.T) {
	if os.Getenv("ANEWHAND_TEST_CHROME") != "1" {
		t.Skip("requires Chrome")
	}
	for _, mode := range []string{"true", "false"} {
		var out bytes.Buffer
		err := execute(t.Context(), []string{"bench", "-realtime=" + mode, "-rounds", "12", "-seed", "93"}, strings.NewReader(""), &out, io.Discard)
		var m measurement
		if err != nil || json.Unmarshal(out.Bytes(), &m) != nil || !m.Verified || m.Rounds != 12 || m.CycleMedianMS <= 0 || m.CycleP95MS < m.CycleMedianMS || m.ActionsPerSecond <= 0 {
			t.Fatal(err, out.String())
		}
		t.Log(out.String())
	}
}

// This is an opt-in test of a real prediction service. It only sends the
// documented practice page image and never opens a device session.
func TestLiveSkyCUAGrounding(t *testing.T) {
	if os.Getenv("ANEWHAND_TEST_SKYCUA") != "1" {
		t.Skip("set ANEWHAND_TEST_SKYCUA=1 and ANEWHAND_SKYCUA_ENDPOINT for external grounding")
	}
	if os.Getenv("ANEWHAND_SKYCUA_ENDPOINT") == "" {
		t.Fatal("explicit ANEWHAND_SKYCUA_ENDPOINT required")
	}
	checkDemoGrounding(t)
}

func TestLoopbackSkyCUAGrounding(t *testing.T) {
	if os.Getenv("ANEWHAND_TEST_CHROME") != "1" {
		t.Skip("requires loopback HTTP")
	}
	target := skycua.Target{Color: "116455", MinPixels: 3500}
	h, err := skycua.Handler(skycua.LocalPolicy(target.Locate), skycua.ServerOptions{Token: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(h)
	defer server.Close()
	t.Setenv("ANEWHAND_SKYCUA_ENDPOINT", server.URL)
	t.Setenv("ANEWHAND_SKYCUA_TOKEN", "test-token")
	checkDemoGrounding(t)
}

func checkDemoGrounding(t *testing.T) {
	t.Helper()
	if err := execute(t.Context(), []string{"ready"}, strings.NewReader(""), io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	args := []string{"predict", "-vision", "-domain", "grounding", "-image", filepath.Join("..", "..", "docs", "demo.jpg"), "定位表单底部标有「创建」的绿色按钮"}
	if err := execute(t.Context(), args, strings.NewReader(""), &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	var pred skycua.Prediction
	if err := json.Unmarshal(out.Bytes(), &pred); err != nil {
		t.Fatal(err)
	}
	if pred.Pixel == nil {
		t.Fatalf("expected a click on the Create button, got %q", pred.Terminal)
	}
	pt := image.Pt(pred.Pixel[0], pred.Pixel[1])
	if !pt.In(image.Rect(417, 495, 863, 543)) {
		t.Fatalf("prediction outside Create button: %v", pt)
	}
	t.Logf("Create button at %v via %s", pt, pred.Route.Accepted)
}
