package skycua

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-json-experiment/json/jsontext"
)

type ClientOptions struct {
	// JSON uses base64 rather than binary multipart parts.
	JSON    bool
	Token   string
	Socket  string // optional Unix-domain socket
	Timeout time.Duration
}
type Client struct {
	endpoint string
	options  ClientOptions
	http     *http.Client
}

func NewClient(endpoint string, o ClientOptions) (*Client, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback())) {
		return nil, errors.New("skycua: configure a trusted HTTPS or loopback HTTP base URL")
	}
	if o.Timeout < 0 {
		return nil, errors.New("skycua: negative timeout")
	}
	if o.Timeout == 0 {
		o.Timeout = 5 * time.Minute
	}
	tr := &http.Transport{MaxIdleConns: 64, MaxIdleConnsPerHost: 64, MaxConnsPerHost: 128, IdleConnTimeout: time.Minute, TLSHandshakeTimeout: 10 * time.Second}
	if o.Socket != "" {
		tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", o.Socket)
		}
	}
	return &Client{endpoint: strings.TrimRight(endpoint, "/"), options: o, http: &http.Client{Transport: tr, Timeout: o.Timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}
func (c *Client) Close() { c.http.CloseIdleConnections() }

func (c *Client) send(ctx context.Context, path, contentType string, b []byte, out any) error {
	method := http.MethodGet
	if b != nil {
		method = http.MethodPost
	}
	r, err := http.NewRequestWithContext(ctx, method, c.endpoint+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	r.Header.Set("Accept", "application/json")
	if c.options.Token != "" {
		r.Header.Set("Authorization", "Bearer "+c.options.Token)
	}
	res, err := c.http.Do(r)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("skycua: %s HTTP %d", path, res.StatusCode)
	}
	const limit = 8 << 20
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return err
	}
	if len(data) > limit || !jsontext.Value(data).IsValid() || json.Unmarshal(data, out) != nil {
		return errors.New("skycua: invalid or oversized response")
	}
	return nil
}
func (c *Client) Ready(ctx context.Context) (map[string]any, error) {
	var info map[string]any
	if err := c.send(ctx, "/readyz", "", nil, &info); err != nil {
		return nil, err
	}
	if info["ready"] != true {
		return info, errors.New("skycua: service not ready")
	}
	return info, nil
}
func (c *Client) Act(ctx context.Context, q Request) (Result, error) {
	b, contentType, err := encode(q, c.options.JSON)
	if err != nil {
		return Result{}, err
	}
	if len(b) > MaxBody {
		return Result{}, errors.New("skycua: request exceeds 96 MiB")
	}
	var r Result
	if err = c.send(ctx, "/v1/cua/act", contentType, b, &r); err != nil {
		return Result{}, err
	}
	return r, r.check(q)
}

// Do not mutate the caller's historical buffers when assigning part names.
func encode(q Request, asJSON bool) ([]byte, string, error) {
	if err := q.Validate(); err != nil {
		return nil, "", err
	}
	if asJSON {
		b, err := json.Marshal(q)
		return b, "application/json", err
	}
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	put := func(f *Image, name string) error {
		part, err := w.CreateFormFile(name, name)
		if err != nil {
			return err
		}
		if _, err := part.Write(f.Data); err != nil {
			return err
		}
		f.Part, f.Data = name, nil
		return nil
	}
	if err := put(&q.Observation, "current"); err != nil {
		return nil, "", err
	}
	q.Frames = append([]Image(nil), q.Frames...)
	for i := range q.Frames {
		if err := put(&q.Frames[i], "history_"+strconv.Itoa(i)); err != nil {
			return nil, "", err
		}
	}
	part, err := w.CreatePart(textproto.MIMEHeader{"Content-Disposition": {`form-data; name="metadata"`}, "Content-Type": {"application/json"}})
	if err != nil {
		return nil, "", err
	}
	if err = json.NewEncoder(part).Encode(q); err != nil {
		return nil, "", err
	}
	if err = w.Close(); err != nil {
		return nil, "", err
	}
	return b.Bytes(), w.FormDataContentType(), nil
}

func decode(r *http.Request) (Request, error) {
	var q Request
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return q, err
	}
	var b []byte
	parts := map[string][]byte{}
	switch kind {
	case "application/json":
		b, err = io.ReadAll(r.Body)
		if err != nil {
			return q, err
		}
	case "multipart/form-data":
		mr, err := r.MultipartReader()
		if err != nil {
			return q, err
		}
		for {
			p, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				return q, err
			}
			name := p.FormName()
			if _, ok := parts[name]; ok || name == "" || len(parts) >= 11 {
				return q, errors.New("invalid multipart parts")
			}
			parts[name], err = io.ReadAll(p)
			if err != nil {
				return q, err
			}
		}
		b = parts["metadata"]
		delete(parts, "metadata")
	default:
		return q, errors.New("unsupported content type")
	}
	if !jsontext.Value(b).IsValid() {
		return q, errors.New("invalid request JSON")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	q.Version, q.Mode = 1, Dual
	if err := dec.Decode(&q); err != nil {
		return q, err
	}
	resolve := func(f *Image) error {
		if kind == "multipart/form-data" {
			if f.Part == "" || f.Data != nil {
				return errors.New("expected image reference")
			}
			name := f.Part
			f.Part, f.Data = "", parts[name]
			delete(parts, name)
		}
		return nil
	}
	if err := resolve(&q.Observation); err != nil {
		return q, err
	}
	for i := range q.Frames {
		if err := resolve(&q.Frames[i]); err != nil {
			return q, err
		}
	}
	if len(parts) > 0 {
		return q, errors.New("unused image parts")
	}
	return q, q.Validate()
}
