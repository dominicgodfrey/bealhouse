package email

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"
)

// captureLog points the default logger at a buffer for one test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

// A delivered message is logged by its provider id, which is the handle on it
// in Resend's dashboard, and not by who it went to or its subject line: an
// owner's notice is subjected with the guest's name, and the journal on the box
// keeps every line for as long as it keeps anything.
func TestASentMessageIsNotLoggedByItsRecipientOrSubject(t *testing.T) {
	logs := captureLog(t)

	var req http.Request
	var body []byte
	sender := resendStub(t, http.StatusOK, `{"id":"a1b2c3"}`, &req, &body)
	msg := Message{Subject: "Balance refused: Ada Lovelace, Oct 13", HTML: "<p>Hello</p>", Text: "Hello\n"}
	if err := sender.Send(context.Background(), "ada@example.com", msg); err != nil {
		t.Fatalf("Send: %v", err)
	}

	out := logs.String()
	for _, part := range []string{"ada@example.com", "Ada Lovelace"} {
		if strings.Contains(out, part) {
			t.Errorf("the log carries %q: %s", part, out)
		}
	}
	if !strings.Contains(out, "a1b2c3") {
		t.Errorf("the log lost the provider's id, the one handle on the message: %s", out)
	}
}

// A refusal from the provider becomes the job's last_error and an Error-level
// line, which is forwarded to Sentry. Resend's refusals can quote the address
// they refused, so an address in the body is taken out before it is kept.
func TestARefusalDoesNotCarryTheRecipientsAddress(t *testing.T) {
	var req http.Request
	var body []byte
	sender := resendStub(t, http.StatusUnprocessableEntity,
		`{"statusCode":422,"name":"validation_error","message":"Invalid `+"`to`"+` field: Ada.Lovelace+inn@Example.com is not allowed"}`,
		&req, &body)

	err := sender.Send(context.Background(), "Ada.Lovelace+inn@Example.com", Message{Subject: "s", HTML: "<p>h</p>"})
	if err == nil {
		t.Fatal("a 422 was reported as sent")
	}
	if strings.Contains(strings.ToLower(err.Error()), "lovelace") {
		t.Errorf("the error carries the recipient: %v", err)
	}
	if !strings.Contains(err.Error(), "validation_error") {
		t.Errorf("the error lost what the provider said: %v", err)
	}
}
