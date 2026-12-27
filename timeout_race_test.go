package surf_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/getangry/surf"
)

// A handler that returns its error just as per-route Timeout fires must not
// race with the request that has already moved on. Meaningful under -race.
func TestRouteTimeoutLateHandlerError(t *testing.T) {
	const requests = 200
	var handlers sync.WaitGroup
	handlers.Add(requests)
	app := surf.NewApp()
	app.Get("/slow", func(w http.ResponseWriter, r *http.Request) error {
		defer handlers.Done()
		<-r.Context().Done()
		return errors.New("late")
	}, surf.Timeout(surf.TimeoutConfig{Timeout: time.Millisecond}))

	for i := 0; i < requests; i++ {
		app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/slow", nil))
	}
	handlers.Wait()
}

// An error returned in time still reaches the error renderer.
func TestRouteTimeoutKeepsHandlerError(t *testing.T) {
	app := surf.NewApp()
	app.Get("/fail", func(w http.ResponseWriter, r *http.Request) error {
		return &surf.HTTPError{Code: http.StatusTeapot, Message: "teapot"}
	}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			done := make(chan struct{})
			go func() { defer close(done); next.ServeHTTP(w, r) }()
			<-done
		})
	})
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest("GET", "/fail", nil))
	if w.Code != http.StatusTeapot {
		t.Errorf("status = %d, want 418", w.Code)
	}
}
