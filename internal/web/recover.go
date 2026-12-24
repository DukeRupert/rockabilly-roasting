package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"runtime/debug"
	"strings"

	sentrygo "github.com/getsentry/sentry-go"
)

// maxPanicStack bounds the stack carried on the request log line.
const maxPanicStack = 16 << 10

// panicError is what a recovered panic becomes on its way to the request log
// line and to Error. It deliberately has no Unwrap: a handler that panics with
// a sentinel (panic(app.ErrOrderNotFound)) must not be mapped to a 404 by
// mapError, and the panic text must never become the answer. mapError sees an
// unmapped error and says "internal server error".
type panicError struct {
	value any
	stack []byte
}

func (p *panicError) Error() string {
	stack := p.stack
	if len(stack) > maxPanicStack {
		stack = append(stack[:maxPanicStack:maxPanicStack], "...[truncated]"...)
	}
	return fmt.Sprintf("panic: %v\n%s", p.value, stack)
}

// reportedToSentry tells loggingMiddleware the panic already went to Sentry as
// an exception event with a stack, so the "request failed" line must not raise
// a second, bare message event for it.
func (p *panicError) reportedToSentry() bool { return true }

// trackedWriter remembers whether anything has been sent, so recoverPanics
// knows whether a status line is still its to write. Informational 1xx
// responses (103 Early Hints) do not count: the real response is still to come.
type trackedWriter struct {
	http.ResponseWriter
	wrote bool
}

func (w *trackedWriter) WriteHeader(code int) {
	if code >= 200 || code == http.StatusSwitchingProtocols {
		w.wrote = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *trackedWriter) Write(b []byte) (int, error) {
	w.wrote = true
	return w.ResponseWriter.Write(b)
}

// Flush sends the headers, so it counts as writing.
func (w *trackedWriter) Flush() {
	w.wrote = true
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *trackedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// recoverPanics turns a handler panic into a 500 that is logged and counted
// like any other.
//
// Without it a panic unwinds past loggingMiddleware and metrics.HTTPMiddleware,
// so the request is absent from the JSON logs and the HTTP metrics, and
// net/http answers by dropping the connection. sentryhttp (Repanic: true)
// reports it and re-panics, which stays as the backstop for anything raised in
// the layers outside this one.
//
// It must sit inside loggingMiddleware, so the request line is written with its
// request_id, and inside markAPIRequests, so a /api/v1 request is answered in
// the API's JSON error body rather than the page shape.
//
// What it does, in order:
//   - http.ErrAbortHandler is re-panicked: it is how a handler asks net/http to
//     abort the response, and it is not a fault.
//   - The panic is sent to Sentry once, as an exception with the stack. Because
//     it is recovered here sentryhttp never sees it, and loggingMiddleware is
//     told not to raise a message event for the same request line.
//   - The error, with its stack, is recorded on the request line before Error
//     is called: the recorder keeps the first error it is given, and Error
//     would otherwise record the stackless one.
//   - Unless a status line has already gone out, Error answers: JSON for a page
//     (as every 500 here does), the error toast for htmx, api.ErrorBody for the
//     API. The panic text never reaches the visitor.
func recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tw := &trackedWriter{ResponseWriter: w}
		defer func() {
			rec := recover()
			if rec == nil {
				return
			}
			if err, ok := rec.(error); ok && errors.Is(err, http.ErrAbortHandler) {
				panic(rec)
			}
			pe := &panicError{value: rec, stack: debug.Stack()}
			reportPanic(r, rec)
			recordRequestError(r.Context(), pe, http.StatusInternalServerError)
			if tw.wrote {
				// Too late to change the status; the log line and the metrics
				// still record the failure. Writing again would splice an
				// error body onto half a page.
				return
			}
			// The handler may have staged headers for a response it never sent.
			// None of them describes this one, and a stale Cache-Control could
			// let a cache keep the error.
			h := w.Header()
			// Set-Cookie is left alone: a cookie staged before the panic is
			// not this code's to take back.
			for _, k := range []string{"Content-Length", "Content-Encoding", "Content-Disposition", "Content-Range", "ETag", "Last-Modified", "Location"} {
				h.Del(k)
			}
			h.Set("Cache-Control", "no-store")
			if !strings.Contains(strings.Join(h.Values("Vary"), ","), "HX-Request") {
				h.Add("Vary", "HX-Request")
			}
			Error(w, r, pe)
		}()
		next.ServeHTTP(tw, r)
	})
}

// reportPanic sends a recovered panic to Sentry as an exception. A no-op when
// Sentry is not configured (the hub has no client).
func reportPanic(r *http.Request, rec any) {
	hub := sentrygo.GetHubFromContext(r.Context())
	if hub == nil {
		hub = sentrygo.CurrentHub()
	}
	var err error
	if e, ok := rec.(error); ok {
		err = e
	} else {
		err = fmt.Errorf("panic: %v", rec)
	}
	hub.RecoverWithContext(context.WithValue(r.Context(), sentrygo.RequestContextKey, r), err)
}
