package assistfacts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

// The Agent's part of an offer is handed on unchanged, a field the Control Plane does not know too,
// because the Agent compares what the press sends back.
func TestShownOffers(t *testing.T) {
	const one = `{"key":"k","version":"1","launch":{"from":"s1","workingCopyId":"wc1","kind":"claude","later":"x"}}`
	raw := json.RawMessage("[" + one + "]")
	for name, c := range map[string]struct {
		who  []string
		err  error
		want string
	}{
		"nobody":   {[]string{}, nil, `[]`},
		"somebody": {[]string{"a@example.com"}, nil, `["a@example.com"]`},
		"not told": {[]string{"a@example.com"}, errors.New("down"), `null`},
	} {
		out, err := shownOffers(context.Background(), raw, func(_ context.Context, at Place) ([]string, error) {
			if at != (Place{From: "s1", WorkingCopyID: "wc1"}) {
				t.Errorf("asked about %+v", at)
			}
			return c.who, c.err
		})
		if want := `[{"offer":` + one + `,"audience":` + c.want + `}]`; err != nil || string(out) != want {
			t.Errorf("%s: %s %v, want %s", name, out, err, want)
		}
	}
	if out, err := shownOffers(context.Background(), nil, nobody); err != nil || string(out) != "[]" {
		t.Errorf("an older Agent: %s %v", out, err)
	}
}

func TestReadPress(t *testing.T) {
	const launch = `{"from":"s1","workingCopyId":"wc1","kind":"codex","route":"r","connection":"c","picked":true}`
	for body, want := range map[string]string{
		`{"offer":{"launch":` + launch + `},"audience":["a"]}`:              `{{s1 wc1} codex r c true [a]}`,
		`{"offer":{"launch":` + launch + `},"audience":[]}`:                 `{{s1 wc1} codex r c true []}`,
		`{"offer":{"launch":` + launch + `},"audience":null}`:               "",
		`{"offer":{"launch":` + launch + `}}`:                               "",
		`{"offer":{"launch":{"from":"../x","kind":"codex"}},"audience":[]}`: "",
		`{"offer":{"launch":{"from":"s1"}},"audience":[]}`:                  "",
		`[`: "",
	} {
		p, err := ReadPress([]byte(body))
		if (err == nil) != (want != "") || (err == nil && fmt.Sprint(p) != want) {
			t.Errorf("%s: %v %v", body, p, err)
		}
	}
}
