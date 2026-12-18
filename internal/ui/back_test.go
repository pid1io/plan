package ui

import (
	"errors"
	"testing"
)

// script answers prompts from a queue and keeps what was asked.
type script struct {
	queue   []string
	asked   []Prompt
	printed []string
}

func (s *script) Print(kind, text string) { s.printed = append(s.printed, text) }
func (s *script) Reveal(string, string)   {}
func (s *script) Roadmap([]string)        {}
func (s *script) Ask(p Prompt) string {
	if len(s.queue) == 0 {
		panic("unexpected prompt: " + p.Question)
	}
	s.asked = append(s.asked, p)
	v := s.queue[0]
	s.queue = s.queue[1:]
	return v
}

func TestRecordGoesBackOneQuestion(t *testing.T) {
	s := &script{}
	Use(s)
	defer Use(nil)

	var name, color string
	var pet int
	var ok bool
	var secret string
	form := func() error {
		Info("hello")
		name = Ask("Name", "ann")
		pet = Choose("Pet", []string{"cat", "dog"}, 0)
		secret, _ = Secret("TOKEN")
		ok = Confirm("Sure?", true)
		color = Ask("Color", "red")
		return nil
	}

	// Back at "Sure?": the answers so far come back with ErrBack.
	s.queue = []string{"bob", "1", "s3cret", BackAnswer}
	got, err := Record(nil, 0, false, form)
	if !errors.Is(err, ErrBack) || len(got) != 3 {
		t.Fatalf("got %d answers, err %v", len(got), err)
	}
	if got[2].value != "" {
		t.Fatal("a secret value was kept")
	}
	if s.asked[0].Back || !s.asked[1].Back || !s.asked[3].Back {
		t.Fatalf("Back offered: %v %v %v", s.asked[0].Back, s.asked[1].Back, s.asked[3].Back)
	}

	// One question back: name and pet are given again silently; the secret
	// is asked again (its value wasn't kept), and Sure? keeps its default.
	s.asked, s.printed = nil, nil
	s.queue = []string{"other", "no", "blue"}
	got, err = Record(got, len(got)-1, false, form)
	if err != nil || len(got) != 5 {
		t.Fatalf("got %d answers, err %v", len(got), err)
	}
	if name != "bob" || pet != 1 || secret != "other" || ok || color != "blue" {
		t.Fatalf("name %q pet %d secret %q ok %v color %q", name, pet, secret, ok, color)
	}
	if s.asked[0].Question != "TOKEN" || len(s.asked) != 3 {
		t.Fatalf("asked %+v", s.asked)
	}
	if len(s.printed) != 0 {
		t.Fatalf("replayed questions printed again: %q", s.printed)
	}

	// Running it again suggests every earlier answer.
	s.asked = nil
	s.queue = []string{"", "1", "x", "", ""}
	if _, err := Record(got, 0, true, form); err != nil {
		t.Fatal(err)
	}
	if s.asked[0].Default != "bob" || s.asked[1].Default != "1" || s.asked[3].Default != "no" || s.asked[4].Default != "blue" {
		t.Fatalf("defaults %q %q %q %q", s.asked[0].Default, s.asked[1].Default, s.asked[3].Default, s.asked[4].Default)
	}
	if !s.asked[0].Back {
		t.Fatal("back=true should offer Back at the first question")
	}

	// A question that has changed stops the replay there.
	s.asked = nil
	s.queue = []string{"0", "y", "", ""}
	got2, err := Record(got, 4, false, func() error {
		name = Ask("Name", "ann")
		pet = Choose("Pet", []string{"cat", "dog", "fish"}, 0) // a new option
		secret, _ = Secret("TOKEN")
		ok = Confirm("Sure?", true)
		return nil
	})
	if err != nil || len(got2) != 4 || name != "bob" || s.asked[0].Question != "Pet" {
		t.Fatalf("err %v, %d answers, name %q, asked %+v", err, len(got2), name, s.asked)
	}

}
