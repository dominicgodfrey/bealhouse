package httpx

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"bealhouse/internal/media"
)

// A photograph that takes longer to arrive than the server's write timeout
// still has to be stored and answered (SWEEP-4).
//
// The server's ReadTimeout and WriteTimeout are short on purpose, so an
// anonymous caller cannot hold a connection open by trickling bytes. But the
// write deadline starts when the headers are read, so it also ran out under an
// owner on slow inn Wi-Fi sending a phone photograph: the file arrived, the
// answer could not be written, and the console reported a failed upload. The
// upload sits behind the session, so it can be given the longer window a large
// file needs without giving it to anyone else.
func TestASlowUploadStillGetsItsAnswer(t *testing.T) {
	store, err := media.New(t.TempDir())
	if err != nil {
		t.Fatalf("preparing the store: %v", err)
	}

	srv := httptest.NewUnstartedServer(uploadPhoto(store))
	srv.Config.ReadTimeout = 300 * time.Millisecond
	srv.Config.WriteTimeout = 300 * time.Millisecond
	srv.Start()
	defer srv.Close()

	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("photo", "room.png")
	if err != nil {
		t.Fatalf("building the form: %v", err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 40, 30))
	for y := range 30 {
		for x := range 40 {
			img.Set(x, y, color.RGBA{uint8(x * 6), uint8(y * 8), 90, 255})
		}
	}
	if err := png.Encode(part, img); err != nil {
		t.Fatalf("encoding the photograph: %v", err)
	}
	if err := form.Close(); err != nil {
		t.Fatalf("closing the form: %v", err)
	}

	// The body in ten pieces over about a second: three times the timeouts.
	pr, pw := io.Pipe()
	go func() {
		data := body.Bytes()
		step := len(data)/10 + 1
		for at := 0; at < len(data); at += step {
			time.Sleep(100 * time.Millisecond)
			if _, err := pw.Write(data[at:min(at+step, len(data))]); err != nil {
				pw.CloseWithError(err)
				return
			}
		}
		pw.Close()
	}()

	req, err := http.NewRequest(http.MethodPost, srv.URL, pr)
	if err != nil {
		t.Fatalf("building the request: %v", err)
	}
	req.Header.Set("Content-Type", form.FormDataContentType())

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("the slow upload got no answer: %v", err)
	}
	defer resp.Body.Close()

	var out struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("status %d and the answer could not be read: %v", resp.StatusCode, err)
	}
	if resp.StatusCode != http.StatusCreated || out.Path == "" {
		t.Errorf("status %d, path %q; want 201 and where the photograph lives", resp.StatusCode, out.Path)
	}
}
