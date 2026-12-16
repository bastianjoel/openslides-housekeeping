package ghserv

import (
	"net/http"
	"time"
)

// RequestEvent reports the lifecycle of one API request: once when the
// request goes out (Start true) and once when the response (or the error)
// arrives (Start false). Events are delivered from request goroutines.
type RequestEvent struct {
	ID      uint64
	Start   bool
	Method  string
	URL     string
	Status  int
	Elapsed time.Duration
	Err     string
}

// observedTransport wraps the client transport and reports every request
// that passes it to the service's observer.
type observedTransport struct {
	base http.RoundTripper
	svc  *Service
}

func (t *observedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	if t.svc == nil {
		return base.RoundTrip(req)
	}
	id := t.svc.nextRequestID.Add(1)
	t.svc.observe(RequestEvent{ID: id, Start: true, Method: req.Method, URL: req.URL.String()})

	start := time.Now()
	resp, err := base.RoundTrip(req)

	done := RequestEvent{ID: id, Start: false, Elapsed: time.Since(start)}
	if err != nil {
		done.Err = err.Error()
	} else {
		done.Status = resp.StatusCode
	}
	t.svc.observe(done)
	return resp, err
}

// observe delivers one request event to the installed observer, if any.
func (s *Service) observe(ev RequestEvent) {
	s.obsMu.Lock()
	fn := s.observerFn
	s.obsMu.Unlock()
	if fn != nil {
		fn(ev)
	}
}

// SetRequestObserver installs a callback that sees every API request of the
// service (the TUI activity log uses it). Pass nil to remove it. The
// callback runs on request goroutines and must not block.
func (s *Service) SetRequestObserver(fn func(RequestEvent)) {
	s.obsMu.Lock()
	s.observerFn = fn
	s.obsMu.Unlock()
}
