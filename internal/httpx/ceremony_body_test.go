package httpx

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Finishing a sign-in or an enrollment reads a body nobody has authenticated
// yet, and has to stop reading it long before it is the size of a photograph
// (SWEEP-5).
//
// Every other JSON body in the server is read through a MaxBytesReader. These
// two were handed to the WebAuthn library as they came, and its decoder reads
// a string to its end: anyone could fetch a ceremony cookie from the begin
// step and then make the server hold a body as large as the proxy lets
// through, a dozen at a time inside the sign-in allowance.
func TestFinishingACeremonyReadsABoundedBody(t *testing.T) {
	h, _, _ := adminRouter(t)

	for _, step := range []struct{ begin, finish, body string }{
		{"/api/admin/auth/login/begin", "/api/admin/auth/login/finish", ""},
		{"/api/admin/auth/enroll/begin", "/api/admin/auth/enroll/finish", `{"token":"not-a-real-one"}`},
	} {
		begin := httptest.NewRequest(http.MethodPost, step.begin, strings.NewReader(step.body))
		begin.RemoteAddr = "203.0.113.10:44444"
		begin.Header.Set("Content-Type", "application/json")
		begin.Header.Set("Sec-Fetch-Site", "same-origin")
		began := httptest.NewRecorder()
		h.ServeHTTP(began, begin)

		// Enrollment with a made-up token sets no ceremony; the body bound has
		// to hold whether or not there is one.
		huge := &countingReader{r: io.MultiReader(
			strings.NewReader(`{"id":"`),
			strings.NewReader(strings.Repeat("a", 8<<20)),
			strings.NewReader(`"}`),
		)}
		finish := httptest.NewRequest(http.MethodPost, step.finish, huge)
		finish.RemoteAddr = "203.0.113.10:44444"
		finish.Header.Set("Content-Type", "application/json")
		finish.Header.Set("Sec-Fetch-Site", "same-origin")
		for _, c := range began.Result().Cookies() {
			finish.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, finish)

		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s answered %d to a forged credential, want 401", step.finish, rec.Code)
		}
		if huge.n > 1<<20 {
			t.Errorf("%s read %d bytes of an unauthenticated body before refusing it", step.finish, huge.n)
		}
	}
}

type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}
