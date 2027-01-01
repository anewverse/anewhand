package main

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/anewverse/anewhand"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func server(s *anewhand.Session, vision bool) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "anewhand", Version: "0.1.0"}, nil)
	spec := s.Spec()
	srv.AddTool(&mcp.Tool{Name: spec.Name, Description: spec.Description, InputSchema: spec.Parameters}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		f, err := s.Invoke(ctx, req.Params.Arguments)
		if err != nil {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}}}, nil
		}
		b, err := json.Marshal(f)
		if err != nil {
			return nil, err
		}
		content := []mcp.Content{&mcp.TextContent{Text: string(b)}}
		if vision && len(f.JPEG) > 0 {
			content = append(content, &mcp.ImageContent{Data: f.JPEG, MIMEType: "image/jpeg"})
		}
		return &mcp.CallToolResult{Content: content, StructuredContent: f}, nil
	})
	return srv
}

func stream(ctx context.Context, in io.Reader, enc *json.Encoder, s *anewhand.Session) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	lines := bufio.NewScanner(in)
	lines.Buffer(make([]byte, 4096), 64<<10)
	input := make(chan string)
	go func() {
		defer close(input)
		for lines.Scan() {
			select {
			case input <- lines.Text():
			case <-ctx.Done():
				return
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case line, ok := <-input:
			if !ok {
				return lines.Err()
			}
			f, err := s.Invoke(ctx, []byte(line))
			if err != nil {
				if e := enc.Encode(map[string]string{"error": err.Error()}); e != nil {
					return e
				}
				if ctx.Err() != nil || errors.Is(err, anewhand.ErrUncertain) || errors.Is(err, anewhand.ErrLimit) {
					return err
				}
			} else if err := enc.Encode(f); err != nil {
				return err
			}
		}
	}
}

// All connections share one target and action budget. Only a single trusted
// host should hold the per-run token, including across CLI invocations.
func serveLocal(ctx context.Context, srv *mcp.Server, port int, token string, log io.Writer) error {
	if len(token) < 32 || strings.ContainsAny(token, " \r\n\t") {
		return errors.New("set anewloop_mcp_token to a fresh random token (at least 32 characters)")
	}
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	ln, err := net.Listen("tcp4", addr)
	if err != nil {
		return err
	}
	defer ln.Close()
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{JSONResponse: true, SessionTimeout: time.Minute})
	local := &http.Server{ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: time.Minute, BaseContext: func(net.Listener) context.Context { return ctx }}
	local.Handler = protect(handler, addr, token)
	stop := context.AfterFunc(ctx, func() { local.Close() })
	defer stop()
	fmt.Fprintf(log, "MCP listening on http://%s/mcp\n", addr)
	err = local.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return ctx.Err()
	}
	return err
}

func protect(next http.Handler, addr, token string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != addr || r.URL.Path != "/mcp" || r.Header.Get("Origin") != "" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
		next.ServeHTTP(w, r)
	})
}
