package sessionproto

import (
	"strings"
	"testing"
)

func TestFormatQuestionAnswer(t *testing.T) {
	questions := []AgentQuestion{
		{ID: "name", Question: "你的名字？"},
		{ID: "city", Question: "在哪个城市？"},
	}
	got := FormatQuestionAnswer(questions, map[string][]string{
		"name": {"小明"},
		"city": {"深圳", "广州"},
	})
	want := "你的名字？: 小明\n在哪个城市？: 深圳、广州"
	if got != want {
		t.Fatalf("format = %q, want %q", got, want)
	}
}

func TestFormatQuestionAnswerWithoutMetadataIsDeterministic(t *testing.T) {
	answers := map[string][]string{"b": {"2"}, "a": {"1"}}
	first := FormatQuestionAnswer(nil, answers)
	for i := 0; i < 20; i++ {
		if got := FormatQuestionAnswer(nil, answers); got != first {
			t.Fatalf("unstable format: %q vs %q", got, first)
		}
	}
	if want := "1\n2"; first != want {
		t.Fatalf("format = %q, want %q", first, want)
	}
}

func TestDeclinedQuestionAnswers(t *testing.T) {
	questions := []AgentQuestion{{ID: ""}, {ID: "city"}}
	got := DeclinedQuestionAnswers(questions)
	if got[SynthesizedQuestionID][0] != QuestionDeclinedAnswer {
		t.Fatalf("synthesized answer = %+v", got)
	}
	if got["city"][0] != QuestionDeclinedAnswer {
		t.Fatalf("city answer = %+v", got)
	}
	empty := DeclinedQuestionAnswers(nil)
	if len(empty) != 1 || empty[SynthesizedQuestionID][0] != QuestionDeclinedAnswer {
		t.Fatalf("empty questions = %+v", empty)
	}
}

func TestQuestionAnswerPayloadDeclineWins(t *testing.T) {
	questions := []AgentQuestion{{ID: "city"}}
	answers, result := QuestionAnswerPayload(questions, map[string][]string{"city": {"draft"}}, true)
	if answers["city"][0] != QuestionDeclinedAnswer || result != MarshalQuestionDeclined() {
		t.Fatalf("decline payload = %+v / %s", answers, result)
	}

	answers, result = QuestionAnswerPayload(questions, map[string][]string{"city": {"深圳"}}, false)
	if answers["city"][0] != "深圳" || !strings.Contains(result, "深圳") {
		t.Fatalf("answer payload = %+v / %s", answers, result)
	}
}

func TestValidQuestionAnswers(t *testing.T) {
	if !ValidQuestionAnswers(map[string][]string{"q": {"a", "b"}}) {
		t.Fatal("normal answer rejected")
	}
	if ValidQuestionAnswers(map[string][]string{"q": {strings.Repeat("x", 4001)}}) {
		t.Fatal("oversized answer accepted")
	}
	many := make(map[string][]string, 11)
	for i := 0; i < 11; i++ {
		many[string(rune('a'+i))] = []string{"x"}
	}
	if ValidQuestionAnswers(many) {
		t.Fatal("too many questions accepted")
	}
}
