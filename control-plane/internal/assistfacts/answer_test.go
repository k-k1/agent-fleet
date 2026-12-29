package assistfacts

import (
	"encoding/json"
	"testing"
)

func TestCheckQuestions(t *testing.T) {
	const ask = `{"session":"s1","created":"c1","askId":"a1","question":"Which?","choices":[{"label":"A"}]}`
	for name, c := range map[string]struct {
		questions, given string
		ok               bool
	}{
		"an older Agent":          {"", "", true},
		"none":                    {"[]", "[]", true},
		"whole":                   {`[{"key":"k","version":"1","ask":` + ask + `}]`, `[{"key":"k","version":"1","label":"A","state":"sent"}]`, true},
		"another type":            {"{}", "", false},
		"without a key":           {`[{"version":"1","ask":` + ask + `}]`, "", false},
		"without an asking":       {`[{"key":"k","version":"1"}]`, "", false},
		"without choices":         {`[{"key":"k","version":"1","ask":{"session":"s1","created":"c1","askId":"a1","question":"Which?"}}]`, "", false},
		"an empty choice":         {`[{"key":"k","version":"1","ask":{"session":"s1","created":"c1","askId":"a1","question":"Which?","choices":[{}]}}]`, "", false},
		"a given without a state": {"", `[{"key":"k","version":"1"}]`, false},
	} {
		if err := checkQuestions(mainAnswer{Questions: json.RawMessage(c.questions), Given: json.RawMessage(c.given)}); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}
