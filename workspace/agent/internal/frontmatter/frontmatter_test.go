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

func TestSplitEdges(t *testing.T) {
	open := "---\nname: thing\nno end\n"
	if m, b := Split(open); len(m) != 0 || b != open {
		t.Errorf("a block without an end: %#v %q, want the whole file as the body", m, b)
	}
	if m, b := Split("---\r\nName: 'thing'\r\n---\r\nHello\r\n"); m["name"] != "thing" || b != "Hello\r\n" {
		t.Errorf("CRLF: %#v %q", m, b)
	}
}
