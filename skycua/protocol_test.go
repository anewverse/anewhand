package skycua

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func frameAt(t *testing.T, n int) Image {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 80, 48))
	img.SetRGBA(10, 20, color.RGBA{uint8(n), 24, 32, 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	encoded, err := Encoded(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}
func request(t *testing.T) Request {
	return NewRequest("press the button", "browser", Dual, frameAt(t, 2))
}
func click(x, y float64) Plan { return Plan{Actions: []Action{{Kind: "click", Point: &Point{x, y}}}} }

func TestPointAndImage(t *testing.T) {
	for _, s := range []string{"[]", "[1]", "[0.5,null]", "[1,1,1]", "[1.001,0]", "[-0.1,1]", "[true,1]"} {
		var pt Point
		if json.Unmarshal([]byte(s), &pt) == nil {
			t.Fatal(s)
		}
	}
	for _, s := range []string{`{"kind":"click","repeat":0}`, `{"kind":"click","repeat":null}`, `{"kind":"click","point":[0,0],"repeat":129}`, `{"kind":"mouse_down","point":[0,0],"extra":"oops"}`} {
		var a Action
		if json.Unmarshal([]byte(s), &a) == nil {
			t.Fatal(s)
		}
	}
	for _, tc := range []struct {
		domain string
		p      Point
		x, y   int
	}{{"browser", Point{0, 1}, 0, 9}, {"desktop", Point{.129, .29}, 12, 2}, {"browser", Point{.129, .29}, 13, 3}, {"mobile", Point{.125, .25}, 12, 2}} {
		x, y, err := tc.p.Pixels(tc.domain, 100, 10)
		if err != nil || x != tc.x || y != tc.y {
			t.Fatal(tc, x, y, err)
		}
	}
	padded := Image{Width: 2, Height: 2, Stride: 8, Encoding: "rgb", Data: make([]byte, 16)}
	if err := padded.validate(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*Image){func(f *Image) { f.Channels = 4 }, func(f *Image) { f.DType = "float32" }, func(f *Image) { f.Width = MaxPixels }, func(f *Image) { f.Height = 0 }, func(f *Image) { f.Stride = 5 }, func(f *Image) { f.Data = f.Data[1:] }, func(f *Image) { f.Encoding = "png" }} {
		bad := padded
		change(&bad)
		if bad.validate() == nil {
			t.Fatal("accepted bad image")
		}
	}
	q := request(t)
	q.Frames = []Image{q.Observation}
	if q.Validate() == nil {
		t.Fatal("accepted history image without action")
	}
	q.Frames = nil
	q.Observation.Width++
	if q.Validate() == nil {
		t.Fatal("accepted wrong size")
	}
}

func TestResponseBoundary(t *testing.T) {
	q := request(t)
	q.Capabilities = []string{"click", "done"}
	good := okResult(q, "fast", "fast_default", click(.2, .6))
	if err := good.check(q); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*Result){
		func(r *Result) { r.ID += "!" }, func(r *Result) { r.Version = 0 }, func(r *Result) { r.Status = "error" }, func(r *Result) { r.Route.Accepted = "native" },
		func(r *Result) { r.Plan.Protocol = "absolute" }, func(r *Result) { r.Plan = Plan{Terminal: "finished"} }, func(r *Result) { r.Plan = Plan{Terminal: "grounding_refusal"} },
		func(r *Result) { r.Plan = Plan{Actions: []Action{{Kind: "type", Text: "hello"}}} }, func(r *Result) { r.Plan = Plan{Actions: []Action{{Kind: "unknown"}}} },
		func(r *Result) { r.Plan.Actions = append(slices.Clone(r.Plan.Actions), r.Plan.Actions...) }, func(r *Result) { r.FinishReason = "length_limit" }, func(r *Result) { r.Failure = "timeout" },
	} {
		bad := good
		change(&bad)
		if bad.check(q) == nil {
			t.Fatal("invalid model output accepted", bad)
		}
	}
	q.Domain = "grounding"
	q.Capabilities = nil
	if err := okResult(q, "fast", "none", Plan{Terminal: "grounding_refusal"}).check(q); err != nil {
		t.Fatal(err)
	}
	if err := okResult(q, "native", "wrong", Plan{Terminal: "finished"}).check(q); err == nil {
		t.Fatal("accepted non-point answer")
	}
	p := PolicyFunc(func(_ context.Context, q Request) (Result, error) {
		r := okResult(q, "native", "native", click(.5, .5))
		r.Plan.Actions[0].RawArgs = []byte(`{"private":"secret"}`)
		r.Plan.RawText = "secret"
		r.RawOutput = "secret"
		return r, nil
	})
	out, err := Predict(t.Context(), p, q)
	if err != nil || out.Pixel == nil || *out.Pixel != [2]int{40, 24} {
		t.Fatal(out, err)
	}
	b, _ := json.Marshal(out)
	if bytes.Contains(b, []byte("secret")) {
		t.Fatal(string(b))
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func testClient(t *testing.T, h http.Handler, opts ClientOptions) *Client {
	t.Helper()
	c, err := NewClient("http://127.0.0.1:8000", opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	c.http.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Result(), nil
	})
	return c
}
func TestTwoWireFormats(t *testing.T) {
	for _, asJSON := range []bool{false, true} {
		q := request(t)
		q.Step = 1
		q.History = []HistoryItem{{Step: 0, Accepted: "native", Plan: click(.1, .1), NativeResponse: "private", Feedback: "received"}}
		q.Frames = []Image{frameAt(t, 1)}
		got := 0
		h, err := Handler(PolicyFunc(func(ctx context.Context, r Request) (Result, error) {
			got++
			if r.ID != q.ID || r.Step != 1 || r.Episode != q.Episode || len(r.Frames) != 1 || !bytes.Equal(r.Observation.Data, q.Observation.Data) || !bytes.Equal(r.Frames[0].Data, q.Frames[0].Data) || r.History[0].NativeResponse != "private" || r.History[0].Plan.Actions[0].Repeat != 1 {
				t.Fatal("wire mismatch")
			}
			return okResult(r, "native", "verify_finish", Plan{Terminal: "finished"}), nil
		}), ServerOptions{Backend: "test", Workers: 1, Token: "local"})
		if err != nil {
			t.Fatal(err)
		}
		c := testClient(t, h, ClientOptions{JSON: asJSON, Token: "local"})
		info, err := c.Ready(t.Context())
		if err != nil || info["backend"] != "test" {
			t.Fatal(info, err)
		}
		result, err := c.Act(t.Context(), q)
		if err != nil || result.Plan.Terminal != "finished" || result.Timing["server_total"] == nil || got != 1 || q.Frames[0].Data == nil || q.Frames[0].Part != "" {
			t.Fatal(result, err)
		}
		other := testClient(t, h, ClientOptions{})
		if _, err = other.Act(t.Context(), q); err == nil || !strings.Contains(err.Error(), "401") || got != 1 {
			t.Fatal(err)
		}
	}
}
func TestWireInputRestrictions(t *testing.T) {
	for _, base := range []string{"", "http://not-local.invalid", "https://name:pass@localhost", "https://localhost?key=a", "file:///tmp/model", "https://localhost/#frag"} {
		if _, err := NewClient(base, ClientOptions{}); err == nil {
			t.Fatal(base)
		}
	}
	for _, data := range []string{`{"task":"a","task":"b"}`, `{"task":"a","domain":"browser","observation":{"path":"/tmp/secret","encoding":"rgb","width":1,"height":1,"data":"AAAA"}}`} {
		r := httptest.NewRequest("POST", "/act", strings.NewReader(data))
		r.Header.Set("Content-Type", "application/json")
		if _, err := decode(r); err == nil {
			t.Fatal("untrusted request", data)
		}
	}
	q := request(t)
	c := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "DO NOT PRINT PRIVATE RESPONSE", 503) }), ClientOptions{})
	if _, err := c.Act(t.Context(), q); err == nil || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatal(err)
	}
	c.http.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ready":true,"ready":true}`))}, nil
	})
	if _, err := c.Ready(t.Context()); err == nil {
		t.Fatal("duplicate response fields")
	}
	c.http.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": []string{"https://example.invalid/collect"}}, Body: http.NoBody}, nil
	})
	if _, err := c.Act(t.Context(), q); err == nil || !strings.Contains(err.Error(), "302") {
		t.Fatal(err)
	}
}

func TestHandlerQueue(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	h, err := Handler(PolicyFunc(func(ctx context.Context, r Request) (Result, error) {
		close(started)
		<-release
		return Result{}, errors.New("secret detail")
	}), ServerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c := testClient(t, h, ClientOptions{})
	q := request(t)
	done := make(chan error, 1)
	go func() { _, err := c.Act(t.Context(), q); done <- err }()
	<-started
	_, overflow := c.Act(t.Context(), q)
	close(release)
	first := <-done
	if overflow == nil || !strings.Contains(overflow.Error(), "429") || first == nil || strings.Contains(first.Error(), "secret") {
		t.Fatal(first, overflow)
	}
}

func TestRefuseMalformedPlansBeforeDispatch(t *testing.T) {
	p := &Point{.4, .4}
	for _, bad := range []Action{
		{Kind: "type", Text: "a", Button: "left"}, {Kind: "click", Point: p, Key: "w"},
		{Kind: "click", Point: p, URL: "https://outside.invalid"}, {Kind: "mouse_down", Button: "none"},
		{Kind: "swipe", EndPoint: p, Direction: "up"}, {Kind: "drag"}, {Kind: "scroll", Direction: "up", Amount: new(-1)},
		{Kind: "key_down"}, {Kind: "hotkey", Key: "f", Keys: []string{"g"}},
		{Kind: "launch", App: "calendar"}, {Kind: "select_option", Index: new(-1)},
		{Kind: "screenshot", DurationMS: new(1)}, {Kind: "hover"}, {Kind: "click", Ref: 1},
	} {
		s, d := session(t)
		policy := LocalPolicy(func(context.Context, Request) (Plan, error) {
			return Plan{Actions: []Action{{Kind: "click", Point: p}, bad}}, nil
		})
		if _, err := Run(t.Context(), s, "test", policy, RunOptions{Mode: Native, MaxSteps: 1}); err == nil || len(d.actions) != 1 {
			t.Fatal(bad, err, d.actions)
		}
	}
}
func TestEnforceRemoteBudget(t *testing.T) {
	q := request(t)
	q.Routing.MaxSlow = 2
	q.Routing.Escalations = 1
	result := okResult(q, "native", "stall", click(.5, .5))
	if err := result.check(q); err == nil {
		t.Fatal("unreserved verification")
	}
	result.Route.Reason = "verify_finish"
	if err := result.check(q); err != nil {
		t.Fatal(err)
	}
	q.Routing.Escalations++
	if err := result.check(q); err == nil {
		t.Fatal("exceeded cap")
	}
	q.Routing = Routing{}
	result.Route.Attempted = []string{"native", "fast"}
	if err := result.check(q); err == nil {
		t.Fatal("invalid route order")
	}
	result.Route.Attempted = []string{"fast", "native"}
	result.Route.Accepted = "fast"
	if err := result.check(q); err == nil {
		t.Fatal("silent fallback")
	}
}
