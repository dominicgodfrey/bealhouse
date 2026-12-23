package email

import "testing"

// The editor lists the fields a message can use, and an owner copies one out of
// that list into a sentence. Every one of them has to compile when they do, or
// the save is refused over a name the screen itself offered.
func TestEveryFieldTheEditorListsCanBeUsed(t *testing.T) {
	r := renderer(t, Brand{})
	for _, name := range Names() {
		for _, f := range Fields(name) {
			body := "<p>[{{.Data." + f.Name + "}}]</p>"
			if f.List {
				body = "<p>[{{range .Data." + f.Name + "}}{{.}}{{end}}]</p>"
			}
			if _, err := r.Preview(name, "Subject", body); err != nil {
				t.Errorf("%s: the listed field %q cannot be used: %v", name, f.Name, err)
			}
		}
	}
}
