package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	sentrygo "github.com/getsentry/sentry-go"
	sentryhttp "github.com/getsentry/sentry-go/http"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/api"
	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/logging"
	"github.com/dukerupert/hiri/internal/platform/metrics"
	"github.com/dukerupert/hiri/internal/platform/ratelimit"
	hiresentry "github.com/dukerupert/hiri/internal/platform/sentry"
	"github.com/dukerupert/hiri/internal/platform/sessions"
	"github.com/dukerupert/hiri/internal/store"
)

const secretPanicText = "kaboom-secret-7731"

// captureLogs points the default logger (what logging.FromContext falls back
// to) at a buffer for the length of the test, optionally fanning Error records
// to Sentry the way cmd/server does.
func captureLogs(t *testing.T, withSentry bool) *bytes.Buffer {
	t.Helper()
	buf := &bytes.Buffer{}
	handlers := []slog.Handler{slog.NewJSONHandler(buf, logging.HandlerOptions(slog.LevelDebug))}
	if withSentry {
		handlers = append(handlers, hiresentry.NewSlogHandler(slog.LevelInfo))
	}
	old := slog.Default()
	slog.SetDefault(logging.NewWithHandlers(handlers...))
	t.Cleanup(func() { slog.SetDefault(old) })
	return buf
}

// requestLine returns the single "request"/"request failed" record.
func requestLine(t *testing.T, buf *bytes.Buffer) map[string]any {
	t.Helper()
	var found []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(l), &m), l)
		if m["msg"] == "request" || m["msg"] == "request failed" {
			found = append(found, m)
		}
	}
	require.Len(t, found, 1, "exactly one request line per request:\n%s", buf.String())
	return found[0]
}

// chain is the part of the router's stack that matters here, in its order.
func chain(inner http.Handler) http.Handler {
	h := recoverPanics(inner)
	h = markAPIRequests(h)
	h = loggingMiddleware(h)
	return requestIDMiddleware(h)
}

func panicHandler(v any) http.Handler {
	return http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(v) })
}

func serve(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestRecoverPanics_PageRequestGetsA500AndALogLine(t *testing.T) {
	buf := captureLogs(t, false)
	w := serve(chain(panicHandler(secretPanicText)), httptest.NewRequest("GET", "/some/page", nil))

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.JSONEq(t, `{"error":"internal server error"}`, w.Body.String())
	assert.NotContains(t, w.Body.String(), secretPanicText, "panic text must never reach the visitor")
	assert.NotContains(t, w.Header().Get("Content-Type"), "html")
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	assert.NotEmpty(t, w.Header().Get("X-Request-ID"))

	line := requestLine(t, buf)
	assert.Equal(t, "request failed", line["msg"])
	assert.Equal(t, "ERROR", line["level"])
	assert.EqualValues(t, 500, line["status"])
	assert.Equal(t, w.Header().Get("X-Request-ID"), line["request_id"])
	errField, _ := line["error"].(string)
	assert.Contains(t, errField, secretPanicText, "the panic belongs on the log line")
	assert.Contains(t, errField, "goroutine", "with its stack")
	assert.Contains(t, errField, "recover_test.go", "the stack names the panicking frame")
}

func TestRecoverPanics_RuntimeErrorPanic(t *testing.T) {
	buf := captureLogs(t, false)
	var m map[string]int
	h := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { m["x"] = 1 }) // assignment to nil map
	w := serve(chain(h), httptest.NewRequest("GET", "/", nil))
	assert.Equal(t, 500, w.Code)
	assert.Contains(t, requestLine(t, buf)["error"], "nil map")
}

func TestRecoverPanics_SentinelPanicIsNotMappedToItsStatus(t *testing.T) {
	captureLogs(t, false)
	w := serve(chain(panicHandler(app.ErrOrderNotFound)), httptest.NewRequest("GET", "/", nil))
	assert.Equal(t, 500, w.Code, "a panic is a fault even when it carries a sentinel that maps to 404")
	assert.JSONEq(t, `{"error":"internal server error"}`, w.Body.String())
}

func TestRecoverPanics_HTMXGetsAToastNotAJSONBody(t *testing.T) {
	buf := captureLogs(t, false)
	r := httptest.NewRequest("POST", "/account/whatever", nil)
	r.Header.Set("HX-Request", "true")
	w := serve(chain(panicHandler(secretPanicText)), r)

	// Same answer Error gives any htmx failure: 200 so htmx swaps the toast in,
	// and HX-Reswap: none so the page the visitor is on stays intact.
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "none", w.Header().Get("HX-Reswap"))
	assert.Contains(t, w.Body.String(), "internal server error")
	assert.NotContains(t, w.Body.String(), secretPanicText)
	assert.Contains(t, w.Header().Values("Vary"), "HX-Request")

	// 200 on the wire, but the line is still the failure it was.
	line := requestLine(t, buf)
	assert.Equal(t, "request failed", line["msg"])
	assert.EqualValues(t, 200, line["status"])
}

func TestRecoverPanics_APIRequestGetsTheAPIErrorBody(t *testing.T) {
	captureLogs(t, false)
	w := serve(chain(panicHandler(secretPanicText)), httptest.NewRequest("GET", api.Prefix+"orders", nil))

	assert.Equal(t, 500, w.Code)
	var body api.ErrorBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
	assert.Equal(t, "internal server error", body.Error)
	assert.Equal(t, api.CodeInternal, body.Code)
	assert.Equal(t, w.Header().Get("X-Request-ID"), body.RequestID)
	assert.NotContains(t, w.Body.String(), secretPanicText)
}

func TestRecoverPanics_PanicBeforeHeadersDropsStagedHeaders(t *testing.T) {
	captureLogs(t, false)
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("Content-Length", "9999")
		w.Header().Set("ETag", `"abc"`)
		panic("late")
	})
	w := serve(chain(h), httptest.NewRequest("GET", "/", nil))
	assert.Equal(t, 500, w.Code)
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	assert.Empty(t, w.Header().Get("ETag"))
	assert.NotEqual(t, "9999", w.Header().Get("Content-Length"))
}

func TestRecoverPanics_PanicAfterHeadersWritesNothingMore(t *testing.T) {
	for name, send := range map[string]func(http.ResponseWriter){
		"after WriteHeader": func(w http.ResponseWriter) { w.WriteHeader(http.StatusAccepted) },
		"after Write":       func(w http.ResponseWriter) { _, _ = io.WriteString(w, "<html>half a pa") },
		"after Flush":       func(w http.ResponseWriter) { w.(http.Flusher).Flush() },
	} {
		t.Run(name, func(t *testing.T) {
			buf := captureLogs(t, false)
			h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				send(w)
				panic(secretPanicText)
			})
			w := serve(chain(h), httptest.NewRequest("GET", "/", nil))

			assert.NotContains(t, w.Body.String(), "internal server error", "no second response spliced on")
			assert.NotContains(t, w.Body.String(), `{"error"`)
			assert.NotContains(t, w.Body.String(), secretPanicText)
			assert.NotEqual(t, http.StatusInternalServerError, w.Code, "the status line had already gone out")

			// The request is still on the books as a failure.
			line := requestLine(t, buf)
			assert.Equal(t, "request failed", line["msg"])
			assert.Contains(t, line["error"], secretPanicText)
		})
	}
}

func TestRecoverPanics_InformationalHeadersDoNotCountAsAResponse(t *testing.T) {
	captureLogs(t, false)
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		panic("after hints")
	})
	w := serve(chain(h), httptest.NewRequest("GET", "/", nil))
	// httptest.ResponseRecorder keeps the first status it is given, 1xx
	// included, which net/http does not; the body is what shows the error
	// response was still written.
	assert.JSONEq(t, `{"error":"internal server error"}`, w.Body.String())
}

func TestRecoverPanics_AbortHandlerIsRepanicked(t *testing.T) {
	buf := captureLogs(t, false)
	assert.PanicsWithValue(t, http.ErrAbortHandler, func() {
		serve(chain(panicHandler(http.ErrAbortHandler)), httptest.NewRequest("GET", "/", nil))
	})
	assert.NotContains(t, buf.String(), "request failed", "an abort is not a fault")
}

func TestRecoverPanics_NoPanicIsUntouched(t *testing.T) {
	buf := captureLogs(t, false)
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, "ok")
	})
	w := serve(chain(h), httptest.NewRequest("GET", "/", nil))
	assert.Equal(t, http.StatusCreated, w.Code)
	assert.Equal(t, "ok", w.Body.String())
	assert.Equal(t, "public, max-age=60", w.Header().Get("Cache-Control"))
	assert.Equal(t, "request", requestLine(t, buf)["msg"])
}

func TestRecoverPanics_FlusherAndUnwrapStillReachTheWriter(t *testing.T) {
	var flushed bool
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, ok := w.(http.Flusher)
		flushed = ok
		assert.NoError(t, http.NewResponseController(w).Flush())
	})
	serve(recoverPanics(h), httptest.NewRequest("GET", "/", nil))
	assert.True(t, flushed)
}

// The request shows up in the HTTP metrics as a 500; before, the panic skipped
// metrics.HTTPMiddleware's recording entirely.
func TestRecoverPanics_RequestIsCountedInHTTPMetrics(t *testing.T) {
	captureLogs(t, false)
	reg := metrics.NewRegistry()
	h := metrics.HTTPMiddleware(reg)(chain(panicHandler("x")))
	serve(h, httptest.NewRequest("GET", "/boom", nil))
	assert.Equal(t, 1.0, testutil.ToFloat64(reg.HTTPRequestsTotal.WithLabelValues("GET", "unmatched", "500")))
	assert.Equal(t, 0.0, testutil.ToFloat64(reg.HTTPRequestsInFlight))
}

// --- Sentry -----------------------------------------------------------------

type captureTransport struct {
	mu     sync.Mutex
	events []*sentrygo.Event
}

func (c *captureTransport) Configure(sentrygo.ClientOptions) {}
func (c *captureTransport) SendEvent(e *sentrygo.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, e)
}
func (c *captureTransport) Flush(time.Duration) bool                { return true }
func (c *captureTransport) FlushWithContext(_ context.Context) bool { return true }
func (c *captureTransport) Close()                                  {}
func (c *captureTransport) all() []*sentrygo.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*sentrygo.Event(nil), c.events...)
}

// withSentry binds a client that records events instead of sending them.
func withSentry(t *testing.T) *captureTransport {
	t.Helper()
	tr := &captureTransport{}
	client, err := sentrygo.NewClient(sentrygo.ClientOptions{Dsn: "https://public@example.invalid/1", Transport: tr})
	require.NoError(t, err)
	hub := sentrygo.CurrentHub()
	old := hub.Client()
	hub.BindClient(client)
	t.Cleanup(func() { hub.BindClient(old) })
	return tr
}

// The full production order: sentryhttp outermost with Repanic, as in NewRouter.
func sentryChain(inner http.Handler) http.Handler {
	return sentryhttp.New(sentryhttp.Options{Repanic: true}).Handle(chain(inner))
}

func TestRecoverPanics_ReportsToSentryExactlyOnceWithAStack(t *testing.T) {
	tr := withSentry(t)
	captureLogs(t, true) // Error records fan out to Sentry, as in cmd/server

	w := serve(sentryChain(panicHandler(errors.New(secretPanicText))), httptest.NewRequest("GET", "/boom", nil))
	require.Equal(t, 500, w.Code)

	events := tr.all()
	require.Len(t, events, 1, "one fault, one Sentry event; got %d", len(events))
	ev := events[0]
	require.NotEmpty(t, ev.Exception, "an exception event, not the bare 'request failed' message")
	assert.Contains(t, ev.Exception[0].Value, secretPanicText)
	require.NotNil(t, ev.Exception[0].Stacktrace)
	assert.NotEmpty(t, ev.Exception[0].Stacktrace.Frames)
	require.NotNil(t, ev.Request, "request data rides along")
	assert.Equal(t, "/boom", ev.Request.URL[strings.Index(ev.Request.URL, "/boom"):])
}

// Control: an ordinary 5xx still raises its one message event through the log
// fanout. Without this the test above could pass because the fanout is broken.
func TestRecoverPanics_OrdinaryFailureStillReportsThroughTheLog(t *testing.T) {
	tr := withSentry(t)
	captureLogs(t, true)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { Error(w, r, errors.New("db down")) })
	w := serve(sentryChain(h), httptest.NewRequest("GET", "/", nil))
	require.Equal(t, 500, w.Code)
	events := tr.all()
	require.Len(t, events, 1)
	assert.Equal(t, "request failed", events[0].Message)
}

func TestRecoverPanics_WorksWithoutSentry(t *testing.T) {
	hub := sentrygo.CurrentHub()
	old := hub.Client()
	hub.BindClient(nil)
	t.Cleanup(func() { hub.BindClient(old) })
	captureLogs(t, true)

	w := serve(sentryChain(panicHandler("no sentry here")), httptest.NewRequest("GET", "/", nil))
	assert.Equal(t, 500, w.Code)
}

func TestRecoverPanics_NonErrorPanicValueIsReported(t *testing.T) {
	tr := withSentry(t)
	captureLogs(t, true)
	serve(sentryChain(panicHandler(struct{ A int }{42})), httptest.NewRequest("GET", "/", nil))
	events := tr.all()
	require.Len(t, events, 1)
	require.NotEmpty(t, events[0].Exception)
	assert.Contains(t, events[0].Exception[0].Value, "panic:")
}

// --- The real router ---------------------------------------------------------

// A panic raised by a real handler behind the real stack: the wholesale portal
// with no WholesaleService wired dereferences nil.
func TestNewRouter_HandlerPanicIsAnswered(t *testing.T) {
	buf := captureLogs(t, false)
	d := newAdminGateDeps()
	reg := metrics.NewRegistry()
	d.AuthService = app.NewAuthService(store.NewStaffStore(), store.NewCustomerStore(), store.NewCustomerUserStore(),
		store.NewMagicLinkStore(), store.NewStaffInviteTokenStore(), store.NewCustomerUserInviteTokenStore(),
		sessions.NewManager(store.NewSessionStore()), audit.NewAuditWriter(), reg)
	d.Metrics = reg
	d.RateLimiter = ratelimit.NewLimiter(ratelimit.NewMemoryStore(time.Minute))
	router := NewRouter(d)

	r := httptest.NewRequest(http.MethodGet, "/wholesale/portal", nil)
	r.AddCookie(&http.Cookie{Name: customerCookieName, Value: customerSessionToken(t, commitCustomer(t, true).ID)})

	var escaped any
	var w *httptest.ResponseRecorder
	func() {
		defer func() { escaped = recover() }()
		w = serve(router, r)
	}()
	require.Nil(t, escaped, "a handler panic must not escape the router")
	assert.Equal(t, 500, w.Code)
	assert.JSONEq(t, `{"error":"internal server error"}`, w.Body.String())
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	line := requestLine(t, buf)
	assert.Equal(t, "request failed", line["msg"])
	assert.Equal(t, w.Header().Get("X-Request-ID"), line["request_id"])
}
