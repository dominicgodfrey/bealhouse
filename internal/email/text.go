package email

import (
	"regexp"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// plainText is the text/plain part of a message, read off its finished HTML.
//
// Derived rather than written as a second template, because a second template
// is a second place for the words to differ — and the owner edits the HTML in
// the console, so a separate text copy would go on saying what the shipped file
// said long after they had changed it. Read off the HTML, the two parts are one
// message by construction.
//
// Why there is a text part at all: a message with only HTML in it scores worse
// with spam filters, and some readers — a screen reader set to plain text, a
// watch, a mail client with HTML switched off — show the text part and nothing
// else. For them the reference, the dates, the amounts and the links are all
// here, in the order the HTML has them.
//
// The shape is deliberately plain. A table row of label and value reads as
// "Reference: BH-7Q2K", a paragraph is followed by a blank line, and a link
// whose address is not already written out beside it gets the address in
// angle brackets after its words, so a button still goes somewhere.
func plainText(doc string) string {
	root, err := html.Parse(strings.NewReader(doc))
	if err != nil {
		// html.Parse does not fail on malformed markup, only on a reader that
		// does; there is no reader here that can. Empty leaves the provider
		// with the HTML alone, which is what was sent before this existed.
		return ""
	}

	// The addresses already written out as text, so a link to one of them is
	// not given its address a second time. The templates print each button's
	// address under it for clients that strip links.
	visible := (&textWriter{}).render(root, nil)

	out := (&textWriter{}).render(root, func(href string) bool {
		return !strings.Contains(visible, href)
	})
	return out
}

var (
	runOfSpace   = regexp.MustCompile(`[ \t\r\f\v]+`)
	spaceAtEdges = regexp.MustCompile(`(?m)^ +| +$`)
	blankLines   = regexp.MustCompile(`\n{3,}`)
)

// textWriter walks a parsed document and writes what a reader sees.
type textWriter struct {
	b strings.Builder
}

// render writes the document. annotate decides whether a link's address is
// appended to its words; nil appends none.
func (w *textWriter) render(n *html.Node, annotate func(href string) bool) string {
	w.walk(n, annotate)
	s := runOfSpace.ReplaceAllString(w.b.String(), " ")
	s = spaceAtEdges.ReplaceAllString(s, "")
	s = blankLines.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s) + "\n"
}

func (w *textWriter) walk(n *html.Node, annotate func(string) bool) {
	switch n.Type {
	case html.TextNode:
		// Whitespace in the source is layout, not content: the templates wrap
		// their sentences at the editor's margin. What survives is one space
		// wherever there was any, so "the <strong>$162.75</strong> balance"
		// keeps both of its spaces and gains none.
		words := strings.Join(strings.Fields(n.Data), " ")
		if words == "" {
			if n.Data != "" {
				w.b.WriteByte(' ')
			}
			return
		}
		if isSpace(n.Data[0]) {
			w.b.WriteByte(' ')
		}
		w.b.WriteString(words)
		if isSpace(n.Data[len(n.Data)-1]) {
			w.b.WriteByte(' ')
		}
		return
	case html.CommentNode, html.DoctypeNode:
		return
	case html.ElementNode:
		switch n.DataAtom {
		case atom.Head, atom.Style, atom.Script, atom.Title:
			return
		case atom.Br:
			w.b.WriteByte('\n')
			return
		case atom.Img:
			w.b.WriteString(attr(n, "alt"))
			return
		case atom.Tr:
			// Only a row of plain cells is a label and a value. A row whose
			// cells hold paragraphs or tables of their own is layout — the
			// letter's frame — and reads as what it holds.
			if !holdsBlocks(n) {
				w.row(n, annotate)
				return
			}
		case atom.A:
			start := w.b.Len()
			w.children(n, annotate)
			words := strings.TrimSpace(w.b.String()[start:])
			href := attr(n, "href")
			if annotate != nil && href != "" && !sameAddress(href, words) && annotate(href) {
				w.b.WriteString(" <" + href + ">")
			}
			return
		}
	}

	w.children(n, annotate)

	if n.Type == html.ElementNode {
		switch n.DataAtom {
		case atom.P, atom.Div, atom.H1, atom.H2, atom.H3, atom.Table, atom.Ul, atom.Ol:
			w.b.WriteString("\n\n")
		case atom.Li:
			w.b.WriteByte('\n')
		}
	}
}

func (w *textWriter) children(n *html.Node, annotate func(string) bool) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		w.walk(c, annotate)
	}
}

// row writes one table row on one line: its cells, joined. Two cells are a
// label and its value, which is every row the templates have that is not a
// button.
func (w *textWriter) row(n *html.Node, annotate func(string) bool) {
	var cells []string
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != html.ElementNode || (c.DataAtom != atom.Td && c.DataAtom != atom.Th) {
			continue
		}
		cell := &textWriter{}
		cell.walk(c, annotate)
		text := strings.TrimSpace(runOfSpace.ReplaceAllString(cell.b.String(), " "))
		// A cell holding several lines — the rooms on a booking — reads as a
		// list on one line rather than breaking the row apart.
		text = strings.Join(strings.FieldsFunc(text, func(r rune) bool { return r == '\n' }), ", ")
		text = strings.TrimSpace(strings.ReplaceAll(text, " ,", ","))
		if text != "" {
			cells = append(cells, text)
		}
	}
	if len(cells) == 2 {
		w.b.WriteString(cells[0] + ": " + cells[1] + "\n")
		return
	}
	for _, c := range cells {
		w.b.WriteString(c + "\n\n")
	}
}

// holdsBlocks reports whether anything inside n is a paragraph or a table.
func holdsBlocks(n *html.Node) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode {
			switch c.DataAtom {
			case atom.P, atom.Table, atom.Div, atom.H1, atom.H2, atom.H3, atom.Ul, atom.Ol:
				return true
			}
		}
		if holdsBlocks(c) {
			return true
		}
	}
	return false
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return strings.TrimSpace(a.Val)
		}
	}
	return ""
}

// sameAddress reports whether a link's words already are its address: the
// href itself, or the href without its scheme and trailing slash, which is how
// the footer prints the site ("thebealhouse.com"). Either way the reader of the
// text part has the address, and a second copy in brackets is noise.
func sameAddress(href, words string) bool {
	bare := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(href, "https://"), "http://"), "/")
	return words == href || words == bare
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\n' || c == '\t' || c == '\r' || c == '\f'
}
