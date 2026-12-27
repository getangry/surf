package surf

import (
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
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

// failingWriter keeps the bytes it was given and reports an error, as
// net/http's HTTP/2 server does when a stream closes mid-write.
type failingWriter struct {
	h    http.Header
	kept []byte
}

func (f *failingWriter) Header() http.Header { return f.h }
func (f *failingWriter) WriteHeader(int)     {}
func (f *failingWriter) Write(b []byte) (int, error) {
	f.kept = b
	return 0, errors.New("stream closed")
}

func TestJSONBufferNotReusedAfterFailedWrite(t *testing.T) {
	for i := 0; i < 50; i++ {
		f := &failingWriter{h: http.Header{}}
		if err := JSON(f, 200, "alice"); err == nil {
			t.Fatal("expected the write error")
		}
		_ = JSON(httptest.NewRecorder(), 200, "bobby")
		if got := string(f.kept); got != "\"alice\"\n" {
			t.Fatalf("bytes still held by the server became %q", got)
		}
	}
}

// A rejection must stay a rejection when the caller discards JSON's error, as
// middleware and custom error renderers do.
func TestJSONEncodeFailureKeepsErrorStatus(t *testing.T) {
	deny := func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = JSON(w, http.StatusUnauthorized, make(chan int))
		})
	}
	mw := NewApp()
	mw.Use(deny)

	renderer := NewApp(
		WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
		WithErrorHandler(func(w http.ResponseWriter, r *http.Request, err error) {
			_ = JSON(w, http.StatusUnprocessableEntity, math.NaN())
		}),
	)
	renderer.Handle("GET", "/", func(c *Context) error { return errors.New("invalid") })

	for _, tc := range []struct {
		name string
		app  *App
		want int
	}{{"middleware", mw, 401}, {"renderer", renderer, 422}} {
		w := httptest.NewRecorder()
		tc.app.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		if w.Code != tc.want || w.Body.Len() != 0 {
			t.Errorf("%s: got %d %q, want %d and no body", tc.name, w.Code, w.Body.String(), tc.want)
		}
	}
}

func TestJSONDoesNotPoolLargeBuffers(t *testing.T) {
	for i := 0; i < 20; i++ {
		if err := JSON(httptest.NewRecorder(), 200, strings.Repeat("x", 2*maxPooledJSON)); err != nil {
			t.Fatal(err)
		}
		if b := jsonBufferPool.Get().(*jsonBuffer); b.buf.Cap() > maxPooledJSON {
			t.Fatalf("pooled a %d-byte buffer", b.buf.Cap())
		}
	}
}
