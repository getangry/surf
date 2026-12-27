package surf

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
)

// nopWriter discards the response, so these benchmarks measure surf rather than
// response recording.
type nopWriter struct{ h http.Header }

func (m *nopWriter) Header() http.Header         { return m.h }
func (m *nopWriter) Write(b []byte) (int, error) { return len(b), nil }
func (m *nopWriter) WriteHeader(int)             {}

type benchItem struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	N    int    `json:"n"`
}
type benchService struct{ n int }

type rewindBody struct{ *strings.Reader }

func (rewindBody) Close() error { return nil }

const benchBody = `{"id":"42","name":"alice","n":7}`

func benchServe(b *testing.B, h http.Handler, method, path string, parallel bool) {
	mk := func() (*nopWriter, *http.Request, func()) {
		w := &nopWriter{h: http.Header{}}
		r, _ := http.NewRequest(method, path, nil)
		r.RemoteAddr = "10.0.0.1:5555"
		r.Header.Set("Origin", "https://x.example")
		reset := func() {}
		if method == "POST" {
			r.Header.Set("Content-Type", "application/json")
			rd := strings.NewReader(benchBody)
			var body io.ReadCloser = rewindBody{rd}
			reset = func() { rd.Reset(benchBody); r.Body = body }
		}
		return w, r, reset
	}
	b.ReportAllocs()
	if parallel {
		b.RunParallel(func(pb *testing.PB) {
			w, r, reset := mk()
			for pb.Next() {
				reset()
				h.ServeHTTP(w, r)
			}
		})
		return
	}
	w, r, reset := mk()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		reset()
		h.ServeHTTP(w, r)
	}
}

func benchApp(mw ...Middleware) *App {
	app := NewApp()
	for _, m := range mw {
		app.Use(m)
	}
	app.Handle("GET", "/x/:id", func(c *Context) error { return c.NoContent(204) })
	return app
}

func benchLogger() *slog.Logger { return slog.New(slog.NewJSONHandler(io.Discard, nil)) }

func benchFullStack() http.Handler {
	return benchApp(Recovery(RecoveryConfig{Logger: benchLogger()}), RequestIDMiddleware("api"), RequestLogger(benchLogger()), NewMetricsRegistry().Middleware(), CORSWithDefaults())
}

var benchValue = benchItem{ID: "42", Name: "alice", N: 7}

// BenchmarkBoilerplate measures each convenience layer on its own, against
// hand-written net/http code where there is a direct equivalent.
func BenchmarkBoilerplate(b *testing.B) {
	run := func(name string, h http.Handler, method string) {
		b.Run(name, func(b *testing.B) { benchServe(b, h, method, "/x/42", false) })
	}
	hf := func(f func(http.ResponseWriter, *http.Request)) http.Handler { return http.HandlerFunc(f) }

	run("json/plain-go", hf(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", jsonContentType)
		w.WriteHeader(200)
		_ = json.NewEncoder(w).Encode(struct {
			Data *benchItem `json:"data"`
		}{&benchValue})
	}), "GET")
	fj := NewApp()
	fj.Handle("GET", "/x/:id", func(c *Context) error { return c.JSONData(&benchValue) })
	run("json/fast", fj, "GET")
	sj := NewApp()
	sj.Get("/x/:id", func(w http.ResponseWriter, r *http.Request) error { return JSONData(w, &benchValue) })
	run("json/standard", sj, "GET")
	hq := NewApp()
	HandleQuery(hq, "GET", "/x/:id", func(c *Context) (benchItem, error) { return benchValue, nil })
	run("json/HandleQuery", hq, "GET")

	run("bind/plain-go", hf(func(w http.ResponseWriter, r *http.Request) {
		var v benchItem
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&v); err != nil {
			panic(err)
		}
		w.Header().Set("Content-Type", jsonContentType)
		_ = json.NewEncoder(w).Encode(&v)
	}), "POST")
	hj := NewApp()
	HandleJSON(hj, "POST", "/x/:id", func(c *Context, v benchItem) (benchItem, error) { return v, nil })
	run("bind/HandleJSON", hj, "POST")

	run("mw/none", benchApp(), "GET")
	run("mw/recovery", benchApp(Recovery(RecoveryConfig{Logger: benchLogger()})), "GET")
	run("mw/requestid-noprefix", benchApp(RequestIDMiddleware("")), "GET")
	run("mw/requestid-prefix", benchApp(RequestIDMiddleware("api")), "GET")
	run("mw/requestlogger", benchApp(RequestLogger(benchLogger())), "GET")
	run("mw/requestlogger-disabled", benchApp(RequestLogger(slog.New(slog.NewJSONHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError})))), "GET")
	run("mw/loginjector", benchApp(RequestIDMiddleware(""), RequestLoggerInjector(benchLogger())), "GET")
	run("mw/metrics", benchApp(NewMetricsRegistry().Middleware()), "GET")
	run("mw/cors", benchApp(CORSWithDefaults()), "GET")
	run("mw/ratelimit", benchApp(RateLimit(RateLimitConfig{RequestsPerSecond: 1e12, Burst: 1e9})), "GET")
	run("mw/timeout", benchApp(TimeoutWithDefaults()), "GET")
	run("stack/full", benchFullStack(), "GET")

	sv := NewApp()
	Provide(sv, &benchService{1})
	sv.Handle("GET", "/x/:id", func(c *Context) error { CtxService[*benchService](c); return c.NoContent(204) })
	run("misc/service-fast", sv, "GET")
	er := NewApp(WithLogger(benchLogger()))
	er.Handle("GET", "/x/:id", func(c *Context) error { return NewHTTPError(404, "nope") })
	run("misc/httperror", er, "GET")
	cm := NewApp()
	pass := func(n CtxHandler) CtxHandler { return func(c *Context) error { return n(c) } }
	cm.Handle("GET", "/x/:id", func(c *Context) error { return c.NoContent(204) }, pass, pass, pass)
	run("misc/ctxmw-x3", cm, "GET")
	pm := NewApp()
	hp := func(n http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { n.ServeHTTP(w, r) })
	}
	noop := func(w http.ResponseWriter, r *http.Request) error { w.WriteHeader(204); return nil }
	pm.Get("/x/:id", noop, hp, hp, hp)
	run("misc/routemw-x3", pm, "GET")
	ps := NewApp()
	ps.Get("/x/:id", noop)
	run("misc/standard-noop", ps, "GET")

	b.Run("parallel/none", func(b *testing.B) { benchServe(b, benchApp(), "GET", "/x/42", true) })
	b.Run("parallel/service", func(b *testing.B) { benchServe(b, sv, "GET", "/x/42", true) })
	b.Run("parallel/metrics", func(b *testing.B) { benchServe(b, benchApp(NewMetricsRegistry().Middleware()), "GET", "/x/42", true) })
	b.Run("parallel/full", func(b *testing.B) { benchServe(b, benchFullStack(), "GET", "/x/42", true) })
}
