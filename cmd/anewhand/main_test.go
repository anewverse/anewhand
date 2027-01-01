package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/anewverse/anewhand"
	"github.com/anewverse/anewhand/agent"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type fixture struct{}

func (fixture) Size() (int, int) { return 100, 100 }
func (fixture) Close() error     { return nil }
func (fixture) Perform(context.Context, anewhand.Action) (anewhand.Frame, error) {
	return anewhand.Frame{Text: "ok", JPEG: []byte("private")}, nil
}

func TestMCP(t *testing.T) {
	for _, vision := range []bool{false, true} {
		ctx := t.Context()
		s, err := anewhand.New(fixture{}, anewhand.Options{AllowInput: true})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		a, b := mcp.NewInMemoryTransports()
		srv, err := server(s, vision).Connect(ctx, a, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer srv.Close()
		client, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, b, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		tools, err := client.ListTools(ctx, nil)
		if err != nil || len(tools.Tools) != 1 || tools.Tools[0].Name != "computer_use" {
			t.Fatal(err, tools)
		}
		call := func(args map[string]any) *mcp.CallToolResult {
			t.Helper()
			r, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "computer_use", Arguments: args})
			if err != nil {
				t.Fatal(err)
			}
			return r
		}
		r := call(map[string]any{"action": "screenshot"})
		if r.IsError || len(r.Content) == 0 || (len(r.Content) == 2) != vision {
			t.Fatal(r)
		}
		if vision && string(r.Content[1].(*mcp.ImageContent).Data) != "private" {
			t.Fatal("missing image")
		}
		var f anewhand.Frame
		if err := json.Unmarshal([]byte(r.Content[0].(*mcp.TextContent).Text), &f); err != nil || f.FrameID == "" {
			t.Fatal(err, f)
		}
		action := map[string]any{"action": "click", "frame": f.FrameID, "x": 0, "y": 0}
		if call(action).IsError || !call(action).IsError {
			t.Fatal("token not single-use")
		}
	}
}

func TestSessionReadOnly(t *testing.T) {
	s, err := anewhand.New(fixture{}, anewhand.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var out bytes.Buffer
	err = stream(t.Context(), strings.NewReader(`{"action":"click"}
{"action":"screenshot"}
`), json.NewEncoder(&out), s)
	if err != nil || !strings.Contains(out.String(), "input is disabled") || !strings.Contains(out.String(), `"text":"ok"`) || strings.Contains(out.String(), "cHJpdmF0ZQ") {
		t.Fatal(err, out.String())
	}
}

func TestStop(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	goals(ctx, strings.NewReader("first\nsecond\n/stop\n"), cancel)
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("stop blocked by queued goals")
	}
}

// A local model stub sees the real page and selects controls by their labels.
func TestRunChrome(t *testing.T) {
	if os.Getenv("ANEWHAND_TEST_CHROME") != "1" {
		t.Skip("requires Chromium")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []struct{ Content string } }
		var turn agent.Turn
		if json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Messages) != 2 || json.Unmarshal([]byte(req.Messages[1].Content), &turn) != nil {
			t.Error("bad model request")
			w.WriteHeader(400)
			return
		}
		click := func(name string) string {
			for _, e := range turn.View.Elements {
				if e.Name == name {
					return fmt.Sprintf(`{"action":"click","ref":%d,"frame":%q}`, e.Ref, turn.View.FrameID)
				}
			}
			return `{"blocked":"missing control"}`
		}
		var decision string
		switch len(turn.Previous) {
		case 0:
			decision = click("任务名称")
		case 1:
			decision = fmt.Sprintf(`{"action":"type","frame":%q,"text":"日报"}`, turn.View.FrameID)
		case 2:
			decision = click("需要复核")
		case 3:
			decision = click("创建")
		default:
			decision = `{"action":"screenshot"}`
			if strings.Contains(turn.View.Text, "已创建：日报（待复核）") {
				decision = `{"done":"已确认"}`
			}
		}
		fmt.Fprintf(w, `{"choices":[{"finish_reason":"stop","message":{"content":%q}}]}`, decision)
	}))
	defer srv.Close()
	t.Setenv("ANEWHAND_ENDPOINT", srv.URL)
	t.Setenv("ANEWHAND_MODEL", "stub")
	t.Setenv("ANEWHAND_API_KEY", "")
	var out bytes.Buffer
	err := execute(t.Context(), []string{"run", "-input", "-expect", "已创建：日报（待复核）", "创建日报"}, strings.NewReader(""), &out, io.Discard)
	if err != nil || !strings.Contains(out.String(), `"verified":true`) {
		t.Fatal(err, out.String())
	}
}

func TestLocalEndpoint(t *testing.T) {
	const addr = "127.0.0.1:8181"
	token := strings.Repeat("x", 32)
	handler := protect(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }), addr, token)
	for _, tc := range []struct {
		host, key, origin string
		want              int
	}{
		{addr, token, "", 204}, {addr, "", "", 401}, {addr, "other", "", 401}, {"example.com", token, "", 403}, {addr, token, "https://example.com", 403},
	} {
		req := httptest.NewRequest("POST", "http://"+tc.host+"/mcp", nil)
		req.Header.Set("Authorization", "Bearer "+tc.key)
		req.Header.Set("Origin", tc.origin)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Fatal(w.Code, tc.want)
		}
	}
}
