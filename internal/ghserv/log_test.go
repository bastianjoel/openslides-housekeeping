package ghserv

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestRequestObserverSeesRequests(t *testing.T) {
	s := newTestService(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"login": "testuser"}`))
	})
	var events []RequestEvent
	s.SetRequestObserver(func(ev RequestEvent) { events = append(events, ev) })

	if _, err := s.UserLogin(context.Background()); err != nil {
		t.Fatalf("UserLogin: %v", err)
	}

	if len(events) != 2 {
		t.Fatalf("got %d events, want 2: %+v", len(events), events)
	}
	start, done := events[0], events[1]
	if !start.Start || start.Method != http.MethodGet || !strings.HasSuffix(start.URL, "/user") {
		t.Errorf("start event = %+v", start)
	}
	if done.Start || done.Status != http.StatusOK || done.Err != "" {
		t.Errorf("done event = %+v", done)
	}
	if start.ID == 0 || start.ID != done.ID {
		t.Errorf("start and done not correlated: %d vs %d", start.ID, done.ID)
	}
}

func TestRequestObserverReportsErrorStatus(t *testing.T) {
	s := newTestService(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message": "Not Found"}`))
	})
	var events []RequestEvent
	s.SetRequestObserver(func(ev RequestEvent) { events = append(events, ev) })

	_, _ = s.UserLogin(context.Background())

	if len(events) != 2 {
		t.Fatalf("got %d events, want 2: %+v", len(events), events)
	}
	if done := events[1]; done.Start || done.Status != http.StatusNotFound || done.Err != "" {
		t.Errorf("done event = %+v, want 404 without transport error", done)
	}
}

func TestRequestObserverWithoutObserverIsHarmless(t *testing.T) {
	s := newTestService(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"login": "testuser"}`))
	})
	// No observer installed: requests still work.
	login, err := s.UserLogin(context.Background())
	if err != nil || login != "testuser" {
		t.Fatalf("UserLogin = %q, %v", login, err)
	}
}
