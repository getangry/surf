package surf

import (
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
)

// An encoding failure must reach the error renderer. The status line used to
// be sent before encoding, so the client got a 200 with an empty body.
func TestJSONEncodeFailureRenders500(t *testing.T) {
	quiet := WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))

	fast := NewApp(quiet)
	fast.Handle("GET", "/", func(c *Context) error { return c.JSONData(math.NaN()) })
	standard := NewApp(quiet)
	standard.Get("/", func(w http.ResponseWriter, r *http.Request) error { return JSONData(w, math.NaN()) })

	for name, app := range map[string]*App{"fast": fast, "standard": standard} {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			app.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
			if w.Code != http.StatusInternalServerError {
				t.Errorf("status = %d, want 500", w.Code)
			}
			if want := "{\"error\":\"Internal Server Error\",\"status\":500}\n"; w.Body.String() != want {
				t.Errorf("body = %q, want %q", w.Body.String(), want)
			}
		})
	}
}

// Buffers are reused, so a failed or longer encode must not leak into the next.
func TestJSONBufferReuse(t *testing.T) {
	for i := 0; i < 50; i++ {
		if err := JSON(httptest.NewRecorder(), 200, []any{"some earlier output", math.NaN()}); err == nil {
			t.Fatal("expected an encoding error")
		}
		_ = JSON(httptest.NewRecorder(), 200, "a much longer value than the next one")
		w := httptest.NewRecorder()
		if err := JSON(w, http.StatusCreated, "ok"); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusCreated || w.Body.String() != "\"ok\"\n" {
			t.Fatalf("got %d %q", w.Code, w.Body.String())
		}
	}
}
