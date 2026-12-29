package main

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runMainEnv makes the test binary behave as the server, so a test can watch
// main exit from the outside.
const runMainEnv = "HIRI_TEST_RUN_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(runMainEnv) == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// A server that cannot start has nothing but Sentry to say so: nobody is
// reading its stdout. The process exits right after logging the error, so the
// event has to be flushed first.
func TestMain_StartupFailureReachesSentry(t *testing.T) {
	var mu sync.Mutex
	var received strings.Builder
	sentry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := io.Reader(r.Body)
		if r.Header.Get("Content-Encoding") == "gzip" {
			if zr, err := gzip.NewReader(r.Body); err == nil {
				body = zr
			}
		}
		b, _ := io.ReadAll(body)
		mu.Lock()
		received.Write(b)
		mu.Unlock()
		_, _ = w.Write([]byte("{}"))
	}))
	defer sentry.Close()

	// No DATABASE_URL, and none of this machine's environment.
	cmd := exec.Command(os.Args[0])
	cmd.Dir = t.TempDir()
	cmd.Env = []string{
		runMainEnv + "=1",
		"SENTRY_DSN=" + strings.Replace(sentry.URL, "http://", "http://key@", 1) + "/1",
	}
	out, err := cmd.CombinedOutput()

	var exit *exec.ExitError
	require.ErrorAs(t, err, &exit, "output: %s", out)
	assert.Equal(t, 1, exit.ExitCode())
	assert.Contains(t, string(out), "DATABASE_URL is required")

	mu.Lock()
	defer mu.Unlock()
	assert.Contains(t, received.String(), "DATABASE_URL is required", "the cause must reach Sentry before the process exits")
}
