package assistfacts

import (
	"encoding/json"
	"fmt"
	"slices"
)

// checkQuestions refuses questions, or answers to them, that the Console could not draw. An older
// Agent sends none.
func checkQuestions(out mainAnswer) error {
	var questions []struct {
		Key, Version string
		Ask          struct {
			Session, Created, AskID, Header, Question string
			Choices                                   []struct{ Label, Description string }
		}
	}
	var given []struct{ Key, Version, Label, State string }
	for _, x := range []struct {
		part string
		raw  json.RawMessage
		into any
	}{{"questions", out.Questions, &questions}, {"given", out.Given, &given}} {
		if len(x.raw) > 0 {
			if err := json.Unmarshal(x.raw, x.into); err != nil {
				return fmt.Errorf("%s of the answer: %w", x.part, err)
			}
		}
	}
	for _, q := range questions {
		if a := q.Ask; q.Key == "" || q.Version == "" || a.Session == "" || a.Created == "" || a.AskID == "" || a.Question == "" || len(a.Choices) == 0 ||
			slices.ContainsFunc(a.Choices, func(c struct{ Label, Description string }) bool { return c.Label == "" }) {
			return fmt.Errorf("a question without its fields")
		}
	}
	for _, g := range given {
		if g.Key == "" || g.Version == "" || g.State == "" {
			return fmt.Errorf("an answered question without its fields")
		}
	}
	return nil
}
