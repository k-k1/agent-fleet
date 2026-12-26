package transcript

import (
	"encoding/json"
	"strings"
	"testing"
)

// checkJSON feeds in to a jsonCheck that has already been used once, as a scanner's is.
func checkJSON(in []byte) bool {
	var j jsonCheck
	for _, c := range []byte(`{"a":[`) {
		j.write(c)
	}
	j.reset()
	for _, c := range in {
		j.write(c)
	}
	return j.done()
}

// jsonCheck stands in for json.Valid on lines too long to hold, so the two must agree.
func FuzzJSONCheck(f *testing.F) {
	for _, in := range []string{
		``, ` `, `{}`, `[]`, ` { "a" : [ 1 , -2.5e+3 , true , false , null , "x" ] } ` + "\r\n",
		`0`, `-0`, `01`, `1.`, `.1`, `1e`, `1e+`, `1E-07`, `-`, `+1`, `00`, `1.2.3`, `1e2.3`, `[0,1]`, `12]`, `[1 2]`,
		`tru`, `true1`, `trux`, `nul`, `falsee`, `[truefalse]`,
		`"\"\\\/\b\f\n\r\t\u00aF"`, `"\x"`, `"\u12g4"`, `"\u123"`, "\"a\tb\"", "\"\x00\"", "\"\x7f\xff\"", `"`, `"\`,
		`{"a"}`, `{"a":}`, `{"a":1,}`, `{,}`, `{1:2}`, `{"a" "b"}`, `{"a":1 "b":2}`, `{"a"::1}`,
		`[,]`, `[1,]`, `[`, `]`, `}`, `{]`, `[}`, `{}}`, `{} {}`, `{},`, `1,`, "\ufeff{}", "{\v}",
		strings.Repeat("[", maxNesting) + strings.Repeat("]", maxNesting),
		strings.Repeat("[", maxNesting+1) + strings.Repeat("]", maxNesting+1),
		strings.Repeat(`{"a":`, maxNesting) + "1" + strings.Repeat("}", maxNesting),
		strings.Repeat(`{"a":`, maxNesting+1) + "1" + strings.Repeat("}", maxNesting+1),
	} {
		f.Add([]byte(in))
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		if got, want := checkJSON(in), json.Valid(in); got != want {
			t.Errorf("%.200q: jsonCheck says %v, json.Valid %v", in, got, want)
		}
	})
}
