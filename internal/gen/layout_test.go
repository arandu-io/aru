package gen_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The layout is the one file `aru make:auth` does not merge: it replaces it
// outright, because the kit's chrome is a different chrome. Everything the
// skeleton put in that file is therefore gone the moment the command runs, and
// gone without a word -- no error, no warning, nothing in the output.
//
// That has now cost two things. First the type: the replacement was typed by
// AuthPage and every page already in the project answered 500. Then the icon:
// the skeleton links /favicon.ico, the kit's layout did not, and the route kept
// answering 200 because a browser asks for that address on its own. Nobody sees
// a favicon that quietly went back to being the default one.
//
// So the check below is not about the icon. It is about the class of loss: the
// structural elements of the skeleton's layout have to survive the replacement,
// whatever they are, and the list is read out of the two files rather than
// written down here.

// skeletonLayoutFixture is the skeleton's layout, pinned.
//
// It lives in another repository -- arandu-io/arandu, which `aru new` clones --
// and CI checks out this one alone, so the copy is what makes the comparison
// below run everywhere. TestTheSkeletonFixtureIsTheSkeletonsLayout is what keeps
// the copy honest whenever the sibling checkout is there.
const skeletonLayoutFixture = "testdata/skeleton/app.kyse.go.golden"

// TestTheKitsLayoutKeepsWhatTheSkeletonsLayoutCarries reads both layouts and
// fails when the generated one lost a structural element of the original.
//
// Presentation is deliberately out of scope: the two share no Tailwind class,
// and they are not meant to. What has to match is what a page cannot put back
// from outside the layout -- the head, and the attribute HTMX reads on <body>.
func TestTheKitsLayoutKeepsWhatTheSkeletonsLayoutCarries(t *testing.T) {
	skeleton := structuralElements(t, "the skeleton's layout", readFixture(t, skeletonLayoutFixture))
	kit := structuralElements(t, "the layout make:auth publishes", authView(t, "layouts/app.kyse.go"))

	have := make(map[string]bool, len(kit))
	for _, element := range kit {
		have[element] = true
	}

	for _, want := range skeleton {
		if !have[want] {
			t.Errorf("the layout `aru make:auth` publishes does not carry %s, which the skeleton's layout does.\n"+
				"The kit replaces the layout instead of merging into it, so whatever the skeleton put there disappears in silence.", want)
		}
	}
}

// TestTheSkeletonFixtureIsTheSkeletonsLayout is the drift guard on the fixture.
//
// A pinned copy that nobody compares is a check that stops checking the day the
// skeleton's layout changes. This one skips in CI, where the sibling checkout
// does not exist, and fails on the machine of whoever changes the skeleton --
// which is the machine where the fix is cheap.
func TestTheSkeletonFixtureIsTheSkeletonsLayout(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	// From internal/gen up to the checkout, then across to the sibling skeleton.
	root := filepath.Dir(filepath.Dir(filepath.Dir(wd)))
	path := filepath.Join(root, "arandu", "resources", "views", "layouts", "app.kyse.go")

	want, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("no skeleton at %s: this test needs the sibling repository", path)
	}
	if string(want) != readFixture(t, skeletonLayoutFixture) {
		t.Errorf("%s is not %s any more.\n"+
			"Copy the skeleton's layout over the fixture, then check that the layout make:auth publishes still carries what it gained.",
			skeletonLayoutFixture, path)
	}
}

// structuralElements is what a layout carries that no page can put back.
//
// Everything inside <head> -- the character set, the viewport, the title, the
// icon, and the stylesheet and the two scripts that address the embedded assets
// -- plus hx-headers on <body>, which is what makes every hx-post pass the CSRF
// check. A page fills a section; it cannot add a meta tag, and it cannot reach
// the body element at all.
func structuralElements(t *testing.T, name, layout string) []string {
	t.Helper()

	body := stripComments(markupOf(layout))
	head := between(t, name, body, "<head>", "</head>")

	elements := headElements(head)
	if len(elements) == 0 {
		t.Fatalf("%s has an empty head: the comparison would pass on anything", name)
	}
	if attribute := csrfAttribute(body); attribute != "" {
		elements = append(elements, attribute)
	} else {
		t.Errorf("%s has no hx-headers on <body>: every hx-post would fail the CSRF check", name)
	}
	return elements
}

// headElements returns the meta, title, link and script elements of a head, one
// normalised string each. Whitespace is collapsed because the two layouts indent
// differently and indentation is not an element.
func headElements(head string) []string {
	var elements []string
	for i := 0; i < len(head); {
		open := strings.IndexByte(head[i:], '<')
		if open < 0 {
			break
		}
		i += open
		end := strings.IndexByte(head[i:], '>')
		if end < 0 {
			break
		}
		tag := head[i : i+end+1]
		i += end + 1

		// <title> is the one whose text is the point, so it is taken whole.
		if strings.HasPrefix(tag, "<title") {
			if close := strings.Index(head[i:], "</title>"); close >= 0 {
				tag += head[i : i+close+len("</title>")]
				i += close + len("</title>")
			}
		}
		if isStructural(tag) {
			elements = append(elements, collapseSpace(tag))
		}
	}
	return elements
}

// isStructural: the elements a head has, and not their closing tags.
func isStructural(tag string) bool {
	for _, prefix := range []string{"<meta", "<title", "<link", "<script", "<base"} {
		if strings.HasPrefix(tag, prefix) {
			return true
		}
	}
	return false
}

// csrfAttribute is the hx-headers attribute of <body>, or empty.
//
// The attribute rather than the whole tag: the class list next to it is
// presentation, and the two layouts style the body differently on purpose.
func csrfAttribute(layout string) string {
	i := strings.Index(layout, "hx-headers=")
	if i < 0 {
		return ""
	}
	rest := layout[i+len("hx-headers="):]
	if rest == "" {
		return ""
	}
	quote := rest[0]
	if quote != '\'' && quote != '"' {
		return ""
	}
	end := strings.IndexByte(rest[1:], quote)
	if end < 0 {
		return ""
	}
	return collapseSpace("hx-headers=" + rest[:end+2])
}

// between returns what lies between two markers, failing when either is absent.
func between(t *testing.T, name, body, open, close string) string {
	t.Helper()
	start := strings.Index(body, open)
	if start < 0 {
		t.Fatalf("%s has no %s", name, open)
	}
	body = body[start+len(open):]
	end := strings.Index(body, close)
	if end < 0 {
		t.Fatalf("%s has no %s", name, close)
	}
	return body[:end]
}

// stripComments removes HTML comments. A layout explains itself in them, and a
// comment that names a tag is not that tag.
func stripComments(body string) string {
	var out strings.Builder
	for {
		i := strings.Index(body, "<!--")
		if i < 0 {
			out.WriteString(body)
			return out.String()
		}
		out.WriteString(body[:i])
		body = body[i+len("<!--"):]
		end := strings.Index(body, "-->")
		if end < 0 {
			return out.String()
		}
		body = body[end+len("-->"):]
	}
}

// collapseSpace makes one space out of every run of whitespace.
func collapseSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// readFixture reads a file out of testdata.
func readFixture(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.FromSlash(path))
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return string(body)
}
