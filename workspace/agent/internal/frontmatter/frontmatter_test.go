package frontmatter

import "testing"

func TestSplit(t *testing.T) {
	meta, body := Split("---\ndescription: \"Do the thing\"\nname: thing\n---\nHello {{repo}}\n")
	if meta["description"] != "Do the thing" || meta["name"] != "thing" {
		t.Fatalf("meta = %#v", meta)
	}
	if body != "Hello {{repo}}\n" {
		t.Fatalf("body = %q", body)
	}
	// No frontmatter → whole content is the body.
	if m, b := Split("just text"); len(m) != 0 || b != "just text" {
		t.Fatalf("no-fm: %#v %q", m, b)
	}
}
