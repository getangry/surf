package surf

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"time"
	"unsafe"
)

// ResponseWriter wraps http.ResponseWriter to track response metrics and
// store custom data.
//
// StartTime is exported and intentionally NOT set by the framework. Callers
// that care about request latency (typically a logging or metrics
// middleware) set it themselves:
//
//	rw := surf.NewResponseWriter(w)
//	rw.StartTime = time.Now()
//
// Skipping the per-request time.Now() saves ~25 ns on Apple Silicon for
// routes that don't time their requests. Latency() returns 0 when StartTime
// is the zero value.
type ResponseWriter struct {
	http.ResponseWriter
	StartTime   time.Time // request start; set by the caller, zero by default
	status      int
	size        int
	written     bool
	wroteHeader bool
	customData  map[string]interface{}
	mu          sync.RWMutex
}

// NewResponseWriter creates a new ResponseWriter. The customData map is
// allocated lazily on first Set, so a response that stores no custom data
// costs nothing extra. StartTime is left as the zero value — set it
// explicitly if you need Latency().
func NewResponseWriter(w http.ResponseWriter) *ResponseWriter {
	return &ResponseWriter{
		ResponseWriter: w,
		status:         http.StatusOK,
	}
}

// initWriter wires up the zero-valued ResponseWriter embedded in a reqState
// or Context to wrap w, avoiding a separate ResponseWriter allocation per
// request. StartTime is left zero (the cost of time.Now() was 25 ns per
// request on the fast path).
func (rw *ResponseWriter) initWriter(w http.ResponseWriter) {
	rw.ResponseWriter = w
	rw.status = http.StatusOK
}

// recycle clears the ResponseWriter so the pooled Context that owns it can
// be reused by a later request.
func (rw *ResponseWriter) recycle() {
	rw.ResponseWriter = nil
	rw.StartTime = time.Time{}
	rw.status = 0
	rw.size = 0
	rw.written = false
	rw.wroteHeader = false
	if rw.customData != nil {
		clear(rw.customData)
	}
}

// WriteString writes s to the response, tracking size like Write. It lets
// callers avoid a []byte conversion for string responses.
//
// The underlying writer's own WriteString is preferred when it has one
// (net/http's response does). Otherwise the string is handed to Write as a
// borrowed byte view rather than a copy, so a string response allocates
// nothing. io.Writer already forbids implementations from modifying or
// retaining the slice they are given, which is exactly what makes the view
// safe; a writer that violates that contract would corrupt the caller's
// string.
func (rw *ResponseWriter) WriteString(s string) (int, error) {
	if !rw.wroteHeader {
		rw.WriteHeader(http.StatusOK)
	}
	var (
		n   int
		err error
	)
	if sw, ok := rw.ResponseWriter.(io.StringWriter); ok {
		n, err = sw.WriteString(s)
	} else {
		n, err = rw.ResponseWriter.Write(stringView(s))
	}
	rw.size += n
	rw.written = true
	return n, err
}

// stringView returns a []byte aliasing s's bytes without copying them. The
// result must never be modified or retained past the call it is passed to.
func stringView(s string) []byte {
	if len(s) == 0 {
		return nil
	}
	return unsafe.Slice(unsafe.StringData(s), len(s))
}

// WriteHeader captures the status code and writes the header
func (rw *ResponseWriter) WriteHeader(status int) {
	if rw.wroteHeader {
		return
	}
	rw.status = status
	rw.wroteHeader = true
	rw.ResponseWriter.WriteHeader(status)
}

// Write writes data to the response and tracks the size
func (rw *ResponseWriter) Write(b []byte) (int, error) {
	if !rw.wroteHeader {
		rw.WriteHeader(http.StatusOK)
	}
	n, err := rw.ResponseWriter.Write(b)
	rw.size += n
	rw.written = true
	return n, err
}

// Status returns the response status code
func (rw *ResponseWriter) Status() int {
	return rw.status
}

// Size returns the response size in bytes
func (rw *ResponseWriter) Size() int {
	return rw.size
}

// Written returns whether the response body has been written. A response
// can have headers committed (status line sent) without a body — see
// Committed.
func (rw *ResponseWriter) Written() bool {
	return rw.written
}

// Committed reports whether the response has started being sent — that is,
// whether WriteHeader or Write has been called. The error renderer consults
// this before writing an error response so a partially-sent response is
// never corrupted.
func (rw *ResponseWriter) Committed() bool {
	return rw.wroteHeader || rw.written
}

// Latency returns the elapsed time since StartTime, or 0 if StartTime was
// never set. Logging middlewares typically set StartTime themselves at the
// top of their wrapper.
func (rw *ResponseWriter) Latency() time.Duration {
	if rw.StartTime.IsZero() {
		return 0
	}
	return time.Since(rw.StartTime)
}

// Set adds a custom value to the ResponseWriter (thread-safe)
func (rw *ResponseWriter) Set(key string, value interface{}) {
	rw.mu.Lock()
	if rw.customData == nil {
		rw.customData = make(map[string]interface{})
	}
	rw.customData[key] = value
	rw.mu.Unlock()
}

// Get retrieves a custom value from the ResponseWriter (thread-safe)
func (rw *ResponseWriter) Get(key string) (interface{}, bool) {
	rw.mu.RLock()
	defer rw.mu.RUnlock()
	val, ok := rw.customData[key]
	return val, ok
}

// GetString retrieves a string value with a default (thread-safe)
func (rw *ResponseWriter) GetString(key string, defaultVal string) string {
	if val, ok := rw.Get(key); ok {
		if str, ok := val.(string); ok {
			return str
		}
	}
	return defaultVal
}

// CustomData returns a copy of the custom data map (thread-safe)
func (rw *ResponseWriter) CustomData() map[string]interface{} {
	rw.mu.RLock()
	defer rw.mu.RUnlock()
	copy := make(map[string]interface{}, len(rw.customData))
	for k, v := range rw.customData {
		copy[k] = v
	}
	return copy
}

// customDataIfAny is CustomData without the map allocation when nothing is set.
func (rw *ResponseWriter) customDataIfAny() map[string]interface{} {
	rw.mu.RLock()
	empty := len(rw.customData) == 0
	rw.mu.RUnlock()
	if empty {
		return nil
	}
	return rw.CustomData()
}

// Hijack implements the http.Hijacker interface
func (rw *ResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if hijacker, ok := rw.ResponseWriter.(http.Hijacker); ok {
		return hijacker.Hijack()
	}
	return nil, nil, errors.New("response writer does not support hijacking")
}

// Flush implements the http.Flusher interface
func (rw *ResponseWriter) Flush() {
	if flusher, ok := rw.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// Push implements the http.Pusher interface
func (rw *ResponseWriter) Push(target string, opts *http.PushOptions) error {
	if pusher, ok := rw.ResponseWriter.(http.Pusher); ok {
		return pusher.Push(target, opts)
	}
	return errors.New("response writer does not support push")
}

// CloseNotify implements the http.CloseNotifier interface.
// Deprecated: Use http.ResponseController or context.Done() instead.
// This method is kept for backwards compatibility but may return nil
// if the underlying ResponseWriter doesn't support it.
func (rw *ResponseWriter) CloseNotify() <-chan bool {
	//nolint:staticcheck // Keeping for backwards compatibility
	if notifier, ok := rw.ResponseWriter.(http.CloseNotifier); ok {
		return notifier.CloseNotify()
	}
	// Return a closed channel instead of nil to prevent nil channel receive bugs
	ch := make(chan bool)
	close(ch)
	return ch
}

// ResponseController returns the response controller for this response
func (rw *ResponseWriter) ResponseController() *http.ResponseController {
	return http.NewResponseController(rw)
}

// GetResponseWriter retrieves the ResponseWriter from the request context.
// It returns nil before the router has begun handling the request.
func GetResponseWriter(r *http.Request) *ResponseWriter {
	if st := stateFromRequest(r); st != nil && st.rw.ResponseWriter != nil {
		return &st.rw
	}
	return nil
}

// ResponseStatus returns the response status code from the context
func ResponseStatus(r *http.Request) int {
	if rw := GetResponseWriter(r); rw != nil {
		return rw.Status()
	}
	return 0
}

// ResponseSize returns the response size in bytes from the context
func ResponseSize(r *http.Request) int {
	if rw := GetResponseWriter(r); rw != nil {
		return rw.Size()
	}
	return 0
}
