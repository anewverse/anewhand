package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"strings"
	"testing"
	"time"

	"github.com/anewverse/anewhand"
)

type driver struct{ calls []string }

func (*driver) Size() (int, int) { return 100, 80 }
func (*driver) Close() error     { return nil }
func (d *driver) Perform(_ context.Context, a anewhand.Action) (anewhand.Frame, error) {
	d.calls = append(d.calls, a.Action)
	return anewhand.Frame{Text: a.Action, JPEG: []byte("private")}, nil
}
func start(t *testing.T) (*anewhand.Session, *driver) {
	t.Helper()
	d := new(driver)
	s, err := anewhand.New(d, anewhand.Options{AllowInput: true, MaxActions: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, d
}

func TestReplaceWhilePlanning(t *testing.T) {
	s, d := start(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	goals := make(chan string, 1)
	var first string
	plan := func(ctx context.Context, turn Turn) (json.RawMessage, error) {
		if len(turn.View.JPEG) != 0 {
			return nil, errors.New("image leaked")
		}
		if turn.Goal == "first" {
			first = turn.View.FrameID
			goals <- "second"
			<-ctx.Done()
			return fmt.Appendf(nil, `{"action":"click","x":1,"y":1,"frame":%q}`, first), nil
		}
		if turn.Goal != "second" || turn.View.FrameID == first {
			return nil, errors.New("did not refresh")
		}
		return []byte(`{"done":"new task"}`), nil
	}
	r, err := Run(ctx, s, "first", plan, Options{Goals: goals})
	if err != nil || r.Verified || r.Answer != "new task" || strings.Join(d.calls, ",") != "screenshot,screenshot" {
		t.Fatal(r, err, d.calls)
	}
}

func TestMalformedOrUnverified(t *testing.T) {
	for _, raw := range []string{`{"done":"yes"}`, `{"done":"a","done":"b"}`, `{"blocked":"no"}`, `{"done":"yes","action":"screenshot"}`, `[{"action":"screenshot"}]`, `{"action":"screenshot"} {}`} {
		s, d := start(t)
		plan := func(context.Context, Turn) (json.RawMessage, error) { return []byte(raw), nil }
		_, err := Run(t.Context(), s, "task", plan, Options{Check: func(anewhand.Frame) bool { return false }})
		if err == nil || len(d.calls) != 1 || raw == `{"done":"yes"}` && !errors.Is(err, ErrUnverified) {
			t.Fatal(raw, err, d.calls)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestChatVisibilityAndTruncation(t *testing.T) {
	if _, err := Chat("http://example.com", "m", ""); err == nil {
		t.Fatal("cleartext remote endpoint")
	}
	for _, vision := range []bool{false, true} {
		s, d := start(t)
		p, err := chat("https://example.com", "test", "example", roundTripFunc(func(r *http.Request) (*http.Response, error) {
			b, _ := io.ReadAll(r.Body)
			if strings.Contains(string(b), "data:image/jpeg;base64,cHJpdmF0ZQ==") != vision || r.Header.Get("Authorization") != "Bearer example" {
				t.Error("vision or auth mismatch")
			}
			const response = `{"choices":[{"finish_reason":"length","message":{"content":"{\"action\":\"screenshot\"}"}}]}`
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(response))}, nil
		}))

		if err != nil {
			t.Fatal(err)
		}
		_, err = Run(t.Context(), s, "task", p, Options{Vision: vision})

		if err == nil || len(d.calls) != 1 {
			t.Fatal(err, d.calls)
		}
	}
}
