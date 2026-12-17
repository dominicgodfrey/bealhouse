package httpx

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5/middleware"
)

// captureJSONLog points the default logger at a buffer, in the JSON shape the
// binary logs in, for one test.
func captureJSONLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

// A handler that panics is reported through slog at error level — the one
// path that reaches Sentry and the structured journal — with where it happened
// and the stack, and the guest gets the same bare 500 as before (P7-OPS-1).
//
// chi's Recoverer, which this replaces, printed a coloured stack straight to
// stderr: a multi-line, unstructured blob in the journal, and nothing at all in
// Sentry, so the one kind of failure nobody anticipated was the one nobody
// would hear about.
func TestAPanickingHandlerIsLoggedAtErrorAndAnswers500(t *testing.T) {
	logs := captureJSONLog(t)

	h := middleware.RequestID(recoverPanics(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		var m map[string]int
		m["boom"]++ // a nil map: the kind of panic nobody writes on purpose
	})))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/booking/BH-ABC234?t=secret-token", nil)
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status %d, want 500", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("body %q; a recovered panic answers with no body, as it always has", rec.Body.String())
	}

	var line map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(logs.Bytes()), &line); err != nil {
		t.Fatalf("the panic was not logged as one JSON line: %v\n%s", err, logs.String())
	}
	if line["level"] != "ERROR" {
		t.Errorf("level %v, want ERROR (Sentry's floor)", line["level"])
	}
	if line["path"] != "/booking/BH-ABC234" {
		t.Errorf("path %v, want the path alone", line["path"])
	}
	if s, _ := line["panic"].(string); !strings.Contains(s, "nil map") {
		t.Errorf("panic %q does not say what went wrong", s)
	}
	if s, _ := line["stack"].(string); !strings.Contains(s, "recover_test.go") {
		t.Errorf("the stack does not reach the handler that panicked:\n%s", s)
	}
	if id, _ := line["request_id"].(string); id == "" {
		t.Error("no request_id, which is what ties the line to the request")
	}
	if strings.Contains(logs.String(), "secret-token") {
		t.Errorf("the manage token reached the log: %s", logs.String())
	}
}

// http.ErrAbortHandler is how a handler deliberately drops a connection, and
// net/http expects to see it: it is passed on rather than turned into a 500,
// and is not reported as a fault.
func TestAnAbortedHandlerIsPassedOnNotReported(t *testing.T) {
	logs := captureJSONLog(t)

	h := recoverPanics(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler)
	}))

	defer func() {
		if p := recover(); p != http.ErrAbortHandler {
			t.Errorf("recovered %v, want http.ErrAbortHandler passed on", p)
		}
		if logs.Len() != 0 {
			t.Errorf("an abort was logged: %s", logs.String())
		}
	}()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	t.Error("the abort did not propagate")
}
