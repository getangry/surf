package surf

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
)

// CtxMiddleware is called for every request, so state it keeps beside the
// handler it returns must never reach another request.
func TestCtxMiddlewareStateIsPerRequest(t *testing.T) {
	var order []string
	mw := func(name string) CtxMiddleware {
		return func(next CtxHandler) CtxHandler {
			user := ""
			return func(c *Context) error {
				if user == "" {
					user = c.Request.Header.Get("X-User")
				}
				order = append(order, name+"="+user)
				return next(c)
			}
		}
	}
	h := func(c *Context) error { return c.NoContent(http.StatusNoContent) }

	app := NewApp()
	app.Handle("GET", "/app", h, mw("a"), mw("b"))
	app.Group("/g").Handle("GET", "/grouped", h, mw("a"), mw("b"))

	for _, path := range []string{"/app", "/g/grouped"} {
		for _, user := range []string{"alice", "bob"} {
			order = nil
			r := httptest.NewRequest("GET", path, nil)
			r.Header.Set("X-User", user)
			app.ServeHTTP(httptest.NewRecorder(), r)
			if want := []string{"a=" + user, "b=" + user}; !slices.Equal(order, want) {
				t.Errorf("%s as %s ran %v, want %v", path, user, order, want)
			}
		}
	}
}

// CORS values share one backing array; adding to a header must not spill over.
func TestCORSHeadersAreIndependent(t *testing.T) {
	cfg := DefaultCORSConfig()
	cfg.AllowOrigins = []string{"https://a.example"}
	cfg.AllowCredentials = true
	cfg.ExposeHeaders = []string{"X-One"}
	h := CORS(cfg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))

	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Origin", "https://a.example")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	want := map[string]string{
		"Access-Control-Allow-Origin":      "https://a.example",
		"Access-Control-Allow-Methods":     "GET, POST, PUT, PATCH, DELETE, HEAD, OPTIONS, QUERY",
		"Access-Control-Allow-Headers":     "Origin, Content-Type, Accept, Authorization, X-Requested-With",
		"Access-Control-Expose-Headers":    "X-One",
		"Access-Control-Allow-Credentials": "true",
		"Access-Control-Max-Age":           "86400",
	}
	for k := range want {
		w.Header().Add(k, "extra")
	}
	for k, v := range want {
		if got := w.Header().Values(k); !slices.Equal(got, []string{v, "extra"}) {
			t.Errorf("%s = %q, want [%q extra]", k, got, v)
		}
	}
}

func TestServicesConcurrentReadWrite(t *testing.T) {
	app := NewApp()
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); app.Set(i, i) }()
		go func() { defer wg.Done(); app.GetService(i) }()
	}
	wg.Wait()
	for i := 0; i < 16; i++ {
		if got := app.GetService(i); got != i {
			t.Errorf("service %d = %v; a concurrent Set was lost", i, got)
		}
	}
}

// What a handler sees must not depend on the log level.
func TestRequestLoggerWrapsWriterAtEveryLevel(t *testing.T) {
	for _, level := range []slog.Level{slog.LevelDebug, slog.LevelError} {
		logger := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: level}))
		h := RequestLogger(logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if rw, ok := w.(*ResponseWriter); !ok || rw.StartTime.IsZero() {
				t.Errorf("level %v: writer is %T, want a timed *ResponseWriter", level, w)
			}
			w.WriteHeader(http.StatusTeapot)
		}))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		if w.Code != http.StatusTeapot {
			t.Errorf("level %v: status = %d, want 418", level, w.Code)
		}
	}
}

// Allocation ceilings for the cheap paths. They avoid sync.Pool, which drops
// items at random under the race detector.
func TestBoilerplateAllocations(t *testing.T) {
	noop := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	quiet := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
	r := httptest.NewRequest("GET", "/", nil)
	w := &nopWriter{h: http.Header{}}
	cors, logger := CORSWithDefaults()(noop), RequestLogger(quiet)(noop)

	for _, tc := range []struct {
		name string
		max  float64
		fn   func()
	}{
		{"cors", 1, func() { cors.ServeHTTP(w, r) }},
		{"disabled request logger", 1, func() { logger.ServeHTTP(w, r) }},
		{"prefixed request id", 2, func() { generateRequestID("api") }},
	} {
		if got := testing.AllocsPerRun(200, tc.fn); got > tc.max {
			t.Errorf("%s: %v allocs, want at most %v", tc.name, got, tc.max)
		}
	}
}

func TestRequestIDFormat(t *testing.T) {
	hostname, err := os.Hostname()
	if err != nil || hostname == "" {
		t.Skip("no hostname on this machine")
	}
	want := regexp.MustCompile("^api-" + regexp.QuoteMeta(hostname) + "-[0-9a-f]{32}$")
	if id := generateRequestID("api"); !want.MatchString(id) {
		t.Errorf("id %q does not match %s", id, want)
	}
}

// Custom data set on the wrapped writer must still reach the log entry.
func TestRequestLoggerIncludesCustomData(t *testing.T) {
	var out strings.Builder
	h := RequestLogger(slog.New(slog.NewTextHandler(&out, nil)))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.(*ResponseWriter).Set("tenant", "acme")
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if !strings.Contains(out.String(), "tenant=acme") {
		t.Errorf("custom data missing from log entry: %s", out.String())
	}
}
