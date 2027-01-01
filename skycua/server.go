package skycua

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

type ServerOptions struct {
	Backend string
	Token   string
	Workers int
	Queue   int
}

// Handler exposes a Policy as a v1 prediction service, never an input endpoint.
// Queue and worker slots bound the number of concurrently buffered requests.
func Handler(policy Policy, o ServerOptions) (http.Handler, error) {
	if policy == nil || o.Workers < 0 || o.Workers > 256 || o.Queue < 0 || o.Queue > 1024 {
		return nil, errors.New("skycua: invalid policy or concurrency limits")
	}
	if o.Workers == 0 {
		o.Workers = 1
	}
	if o.Backend == "" {
		o.Backend = "anewhand"
	}
	workers := make(chan struct{}, o.Workers)
	admission := make(chan struct{}, o.Workers+o.Queue)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != "" {
			http.Error(w, "forbidden", 403)
			return
		}
		if o.Token != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+o.Token)) != 1 {
			http.Error(w, "unauthorized", 401)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/readyz", "/healthz", "/v1/cua/info", "/capabilities":
			if r.Method != http.MethodGet {
				http.Error(w, "expected GET", 405)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"ready": true, "backend": o.Backend, "version": 1, "modes": []Mode{Dual, Fast, Native, Direct}, "workers": o.Workers, "pending": len(admission)})
			return
		case "/act", "/v1/cua/act":
			if r.Method != http.MethodPost {
				http.Error(w, "expected POST", 405)
				return
			}
		default:
			http.NotFound(w, r)
			return
		}
		start := time.Now()
		select {
		case admission <- struct{}{}:
			defer func() { <-admission }()
		default:
			http.Error(w, "queue full", 429)
			return
		}
		select {
		case <-r.Context().Done():
			return
		case workers <- struct{}{}:
			defer func() { <-workers }()
		}
		queued := ms(time.Since(start))
		r.Body = http.MaxBytesReader(w, r.Body, MaxBody)
		q, err := decode(r)
		if err != nil {
			http.Error(w, "invalid SkyCUA v1 request", 400)
			return
		}
		result, err := policy.Act(r.Context(), q)
		if r.Context().Err() != nil {
			return
		}
		if err != nil || result.check(q) != nil {
			if result.Status != "error" || result.ID != q.ID || result.Version != 1 {
				result = baseFailure(q, "fast", "model_error")
			}
		}
		result.Timing = sumMaps(result.Timing, map[string]*float64{"queue": &queued})
		result.Timing["server_total"] = new(ms(time.Since(start)))
		json.NewEncoder(w).Encode(result)
	}), nil
}
