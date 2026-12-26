package surf

import (
	"context"
	"net/http"
	"sync"
)

// stateKey is the single context key under which per-request framework state
// is stored.
type stateKey struct{}

// paramKV is one resolved path parameter. Parameters are kept in a slice
// rather than a map: routes have very few of them, so a linear scan is faster
// and avoids a map allocation per request.
type paramKV struct {
	key string
	val string
}

// inlineParams is the number of path parameters a request can resolve without
// a separate slice allocation. Routes rarely exceed this.
const inlineParams = 8

// reqState holds all per-request framework data: the owning App, the wrapped
// ResponseWriter, and resolved path parameters. Exactly one is attached to
// each request under stateKey.
//
// reqState implements context.Context by embedding the request's original
// context and overriding Value. This lets surf attach every piece of
// per-request state with a single r.WithContext call instead of one
// context.WithValue per datum — the difference between ~12 allocations and 2.
//
// reqState IS pooled for performance. The Timeout middleware concern is handled
// by the recycled flag: if a goroutine outlives ServeHTTP and tries to use a
// recycled state, Value() returns nil for stateKey, causing handlers to fail
// safely rather than writing through freed memory.
type reqState struct {
	context.Context // the request's original context; provides Deadline/Done/Err
	app             *App
	rw              ResponseWriter
	params          []paramKV
	paramsBuf       [inlineParams]paramKV
	recycled        bool // guard against use-after-recycle
}

var reqStatePool = sync.Pool{New: func() any {
	st := &reqState{}
	st.params = st.paramsBuf[:0]
	return st
}}

// getReqState checks out a reqState from the pool.
func getReqState(app *App, parent context.Context) *reqState {
	st := reqStatePool.Get().(*reqState)
	st.Context = parent
	st.app = app
	st.rw.initWriter(nil) // will be set by caller
	st.params = st.paramsBuf[:0]
	st.recycled = false
	return st
}

// putReqState returns a reqState to the pool after resetting it.
func putReqState(st *reqState) {
	st.Context = nil
	st.app = nil
	st.rw.recycle()
	st.params = st.paramsBuf[:0]
	st.recycled = true
	reqStatePool.Put(st)
}

// Value returns the reqState itself for stateKey, delegating everything else
// to the embedded parent context.
func (st *reqState) Value(key any) any {
	if st.recycled {
		return nil
	}
	if _, ok := key.(stateKey); ok {
		return st
	}
	return st.Context.Value(key)
}

// newReqState creates the per-request state, parenting it on the request's
// current context and pointing params at the inline buffer.
func newReqState(app *App, parent context.Context) *reqState {
	return getReqState(app, parent)
}

// stateFromRequest returns the reqState attached to r, or nil if r did not
// pass through surf's ServeHTTP.
func stateFromRequest(r *http.Request) *reqState {
	st, _ := r.Context().Value(stateKey{}).(*reqState)
	return st
}
