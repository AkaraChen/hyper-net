package hyper

import (
	"net/http"
	"sync"
)

type responseWriter struct {
	http.ResponseWriter
	status        int
	written       bool
	ctx           *Context
	route         string
	recoverActive bool
	trackRoute    bool
	inlineCtx     Context
}

var responseWriterPool = sync.Pool{
	New: func() any {
		rw := &responseWriter{}
		rw.inlineCtx.Header = &rw.inlineCtx.header
		rw.inlineCtx.Body = &rw.inlineCtx.body
		return rw
	},
}

func acquireResponseWriter(w http.ResponseWriter) *responseWriter {
	rw := responseWriterPool.Get().(*responseWriter)
	rw.ResponseWriter = w
	rw.status = http.StatusOK
	rw.written = false
	rw.ctx = nil
	rw.route = ""
	rw.recoverActive = false
	rw.trackRoute = false
	return rw
}

func releaseResponseWriter(rw *responseWriter) {
	if rw == nil {
		return
	}
	rw.ResponseWriter = nil
	rw.status = 0
	rw.written = false
	rw.ctx = nil
	rw.route = ""
	rw.recoverActive = false
	rw.trackRoute = false
	responseWriterPool.Put(rw)
}

func findResponseWriter(w http.ResponseWriter) *responseWriter {
	for w != nil {
		if rw, ok := w.(*responseWriter); ok {
			return rw
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return nil
		}
		w = u.Unwrap()
	}
	return nil
}

func setRouteOnResponseWriters(w http.ResponseWriter, route string) {
	if route == "" {
		return
	}
	for w != nil {
		if rw, ok := w.(*responseWriter); ok && rw.route == "" {
			rw.route = route
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = u.Unwrap()
	}
}

func acquireOrReuseResponseWriter(w http.ResponseWriter) (*responseWriter, bool) {
	if rw := findResponseWriter(w); rw != nil {
		return rw, false
	}
	return acquireResponseWriter(w), true
}

func wrapResponseWriter(w http.ResponseWriter) *responseWriter {
	if rw := findResponseWriter(w); rw != nil {
		return rw
	}
	return &responseWriter{
		ResponseWriter: w,
		status:         http.StatusOK,
	}
}

func (rw *responseWriter) WriteHeader(code int) {
	if rw.written {
		return
	}
	rw.status = code
	rw.written = true
	rw.ResponseWriter.WriteHeader(code)
}

func (rw *responseWriter) Write(b []byte) (int, error) {
	if !rw.written {
		rw.WriteHeader(http.StatusOK)
	}
	return rw.ResponseWriter.Write(b)
}

// Unwrap exposes the underlying ResponseWriter for http.ResponseController and Huma.
func (rw *responseWriter) Unwrap() http.ResponseWriter {
	return rw.ResponseWriter
}

// Flush forwards streaming flushes when the underlying writer supports http.Flusher.
func (rw *responseWriter) Flush() {
	if f, ok := rw.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
