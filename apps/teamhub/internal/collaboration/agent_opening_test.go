package collaboration

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/typedcard"
)

func TestBlankAgentQuestionOffersDistinctOptionsFromThePool(t *testing.T) {
	for range 20 {
		opening := blankAgentQuestion()
		if opening.Kind != typedcard.DecisionKindQuestion || len(opening.Questions) != 1 {
			t.Fatalf("opening=%+v", opening)
		}
		question := opening.Questions[0]
		if question.Prompt != blankAgentPrompt || question.Input != "radio" || len(question.Options) != blankAgentOfferedOption {
			t.Fatalf("question=%+v", question)
		}
		seen := map[string]bool{}
		for index, option := range question.Options {
			if option.ID != []string{"o1", "o2", "o3"}[index] || seen[option.Label] || !slices.Contains(blankAgentOptions, option.Label) {
				t.Fatalf("options=%+v", question.Options)
			}
			seen[option.Label] = true
		}
	}
}

func TestNormalizeBlankAgentOpening(t *testing.T) {
	got, err := normalizeBlankAgentOpening(&BlankAgentOpening{
		Greeting:       "  Bonjour Alice  ",
		CardTitle:      "  Demarrage  ",
		QuestionPrompt: "  En quoi puis-je vous aider ?  ",
		Options:        []string{"  Rechercher un sujet  ", "Relire mon code"},
	})
	if err != nil {
		t.Fatalf("normalizeBlankAgentOpening: %v", err)
	}
	if got.Greeting != "Bonjour Alice" || got.CardTitle != "Demarrage" || got.QuestionPrompt != "En quoi puis-je vous aider ?" {
		t.Fatalf("got=%+v", got)
	}
	if !slices.Equal(got.Options, []string{"Rechercher un sujet", "Relire mon code"}) {
		t.Fatalf("options=%v", got.Options)
	}
	decision := blankAgentOpeningDecision(*got)
	if decision.Kind != typedcard.DecisionKindQuestion || decision.Prompt != "Demarrage" || len(decision.Questions) != 1 {
		t.Fatalf("decision=%+v", decision)
	}
	if decision.Questions[0].Options[0].ID != "o1" || decision.Questions[0].Options[1].ID != "o2" {
		t.Fatalf("decision options=%+v", decision.Questions[0].Options)
	}

	nilOpening, err := normalizeBlankAgentOpening(nil)
	if err != nil || nilOpening != nil {
		t.Fatalf("nil opening=(%v, %v)", nilOpening, err)
	}

	valid := BlankAgentOpening{
		Greeting:       "Hi",
		CardTitle:      "Start",
		QuestionPrompt: "Help?",
		Options:        []string{"Option A"},
	}
	for name, bad := range map[string]BlankAgentOpening{
		"blank greeting":   {Greeting: "  ", CardTitle: valid.CardTitle, QuestionPrompt: valid.QuestionPrompt, Options: valid.Options},
		"long greeting":    {Greeting: strings.Repeat("a", maxOpeningTextRunes+1), CardTitle: valid.CardTitle, QuestionPrompt: valid.QuestionPrompt, Options: valid.Options},
		"blank title":      {Greeting: valid.Greeting, CardTitle: "", QuestionPrompt: valid.QuestionPrompt, Options: valid.Options},
		"blank question":   {Greeting: valid.Greeting, CardTitle: valid.CardTitle, QuestionPrompt: " ", Options: valid.Options},
		"empty options":    {Greeting: valid.Greeting, CardTitle: valid.CardTitle, QuestionPrompt: valid.QuestionPrompt},
		"blank option":     {Greeting: valid.Greeting, CardTitle: valid.CardTitle, QuestionPrompt: valid.QuestionPrompt, Options: []string{" "}},
		"duplicate option": {Greeting: valid.Greeting, CardTitle: valid.CardTitle, QuestionPrompt: valid.QuestionPrompt, Options: []string{"Same", " Same "}},
		"long option":      {Greeting: valid.Greeting, CardTitle: valid.CardTitle, QuestionPrompt: valid.QuestionPrompt, Options: []string{strings.Repeat("x", maxOpeningOptionRunes+1)}},
		"invalid utf8":     {Greeting: "\xff", CardTitle: valid.CardTitle, QuestionPrompt: valid.QuestionPrompt, Options: valid.Options},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := normalizeBlankAgentOpening(&bad); !errors.Is(err, ErrInvalidOpening) {
				t.Fatalf("err=%v want ErrInvalidOpening", err)
			}
		})
	}
}

func TestGreetingName(t *testing.T) {
	for input, want := range map[string]string{
		"Alice Chen":          "Alice",
		" alice@example.com ": "alice",
		"  ":                  "there",
	} {
		if got := GreetingName(input); got != want {
			t.Fatalf("GreetingName(%q)=%q want %q", input, got, want)
		}
	}
}
