package surf_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/getangry/surf"
)

// These tests pin why reqState must not be pooled: it is the request's
// context.Context, so anything holding r.Context() can outlive ServeHTTP.
// Recycling it hands one request's parameters and values to another.

type lifetimeUserKey struct{}

func lifetimeWithUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), lifetimeUserKey{}, r.Header.Get("X-User"))))
	})
}

func serveAs(h http.Handler, path, user string) {
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set("X-User", user)
	h.ServeHTTP(httptest.NewRecorder(), req)
}

// A handler timed out by per-route Timeout keeps running while another request is served.
func TestRequestLifetime_RouteTimeoutKeepsOwnState(t *testing.T) {
	app := surf.NewApp()
	app.Use(lifetimeWithUser)
	timedOut, resume, checked, done := make(chan bool), make(chan bool), make(chan bool), make(chan string, 1)
	app.Get("/slow/:id", func(w http.ResponseWriter, r *http.Request) error {
		<-resume
		done <- fmt.Sprintf("id=%q user=%v", surf.Param(r, "id"), r.Context().Value(lifetimeUserKey{}))
		return nil
	}, surf.Timeout(surf.TimeoutConfig{Timeout: 10 * time.Millisecond}))
	app.Get("/other/:id", func(w http.ResponseWriter, r *http.Request) error {
		close(timedOut)
		<-checked
		return nil
	})
	serveAs(app, "/slow/alice-doc", "alice")
	go serveAs(app, "/other/bob-doc", "bob")
	<-timedOut
	close(resume)
	got := <-done
	close(checked)
	if want := `id="alice-doc" user=alice`; got != want {
		t.Fatalf("alice's handler saw %s; want %s", got, want)
	}
}

// The standard detach idiom: context.WithoutCancel(r.Context()).
func TestRequestLifetime_WithoutCancelKeepsOwnValues(t *testing.T) {
	app := surf.NewApp()
	app.Use(lifetimeWithUser)
	var bg context.Context
	app.Get("/a/:id", func(w http.ResponseWriter, r *http.Request) error {
		bg = context.WithoutCancel(r.Context())
		return nil
	})
	inB, release := make(chan bool), make(chan bool)
	app.Get("/b/:id", func(w http.ResponseWriter, r *http.Request) error {
		close(inB)
		<-release
		return nil
	})
	serveAs(app, "/a/1", "alice")
	go serveAs(app, "/b/2", "bob")
	<-inB
	got := bg.Value(lifetimeUserKey{})
	close(release)
	if got != "alice" {
		t.Fatalf("alice's background ctx has user %v", got)
	}
}

// A goroutine that touches r.Context() after the handler returned.
func TestRequestLifetime_ContextUsableAfterReturn(t *testing.T) {
	app := surf.NewApp()
	var ctx context.Context
	app.Get("/a/:id", func(w http.ResponseWriter, r *http.Request) error { ctx = r.Context(); return nil })
	serveAs(app, "/a/1", "alice")
	defer func() {
		if p := recover(); p != nil {
			t.Fatalf("ctx.Err() panicked: %v", p)
		}
	}()
	_ = ctx.Err()
}
