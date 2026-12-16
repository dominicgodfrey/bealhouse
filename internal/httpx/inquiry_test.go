package httpx

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"bealhouse/internal/console"
	"bealhouse/internal/gateway"
	"bealhouse/internal/testdb"
)

// postInquiry sends one submission through the real handler, inside a
// rolled-back transaction.
func postInquiry(t *testing.T, in map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	tx := testdb.Tx(t, testdb.Connect(t))
	ops := console.New(tx, nil, console.Letterhead{}, console.Processor{Gateway: gateway.Disabled{}})

	body, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	submitInquiry(ops)(rec, httptest.NewRequest(http.MethodPost, "/api/inquiries", bytes.NewReader(body)))
	return rec
}

// The form lets a guest write four thousand characters, and the server takes
// four thousand — counted in characters, not bytes. A message written in a
// language whose letters take three bytes each (Korean, Japanese, Chinese) is
// three times the size on the wire, and it was refused as unreadable JSON by a
// body limit sized for English (SWEEPWEB-10).
func TestAMessageAsLongAsTheFormAllowsIsAcceptedInAnyScript(t *testing.T) {
	rec := postInquiry(t, map[string]any{
		"name":    "김민준",
		"email":   "guest@example.test",
		"message": strings.Repeat("안", 4000),
		"kind":    "contact",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("a 4,000-character Korean message answered %d %s, want 201", rec.Code, rec.Body)
	}
}

// A party size past what a 32-bit column holds used to wrap round to a
// negative number, fail the column's CHECK and answer "something went wrong".
// It is the guest's typo, and it gets a sentence (SWEEPWEB-10).
func TestAnAbsurdPartySizeIsRefusedInWords(t *testing.T) {
	rec := postInquiry(t, map[string]any{
		"name":      "A. Guest",
		"email":     "guest@example.test",
		"message":   "A wedding",
		"partySize": 3_000_000_000,
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("party of three billion answered %d %s, want 400", rec.Code, rec.Body)
	}
}
