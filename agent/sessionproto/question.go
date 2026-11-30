package sessionproto

import (
	"encoding/json"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	cortexsession "github.com/xichan96/cortex/dino/session"
)

const (
	// QuestionTTL is how long an unanswered question stays answerable.
	QuestionTTL = 30 * time.Minute
	// SynthesizedQuestionID is used when cortex only provides a single string
	// question and the protocol needs a stable question id.
	SynthesizedQuestionID = "question"
	// QuestionDeclinedAnswer is the sentinel written when the user declines.
	QuestionDeclinedAnswer = "用户拒绝回答"
)

// QuestionsFromEvent converts a dino question event into protocol questions.
// Structured questions are preferred; a single text question is synthesized.
func QuestionsFromEvent(ev *cortexsession.Event) []AgentQuestion {
	if ev == nil {
		return nil
	}
	if len(ev.Questions) > 0 {
		out := make([]AgentQuestion, 0, len(ev.Questions))
		for _, q := range ev.Questions {
			item := AgentQuestion{
				ID:          strings.TrimSpace(q.ID),
				Header:      strings.TrimSpace(q.Header),
				Question:    strings.TrimSpace(q.Question),
				MultiSelect: q.MultiSelect,
				IsSecret:    q.IsSecret,
			}
			if item.ID == "" {
				item.ID = SynthesizedQuestionID
			}
			for _, opt := range q.Options {
				item.Options = append(item.Options, AgentQuestionOption{
					Label:       strings.TrimSpace(opt.Label),
					Description: strings.TrimSpace(opt.Description),
					Preview:     opt.Preview,
				})
			}
			out = append(out, item)
		}
		if len(out) > 0 {
			return out
		}
	}
	text := strings.TrimSpace(ev.Question)
	if text == "" {
		return nil
	}
	return []AgentQuestion{{
		ID:       SynthesizedQuestionID,
		Header:   "问题",
		Question: text,
	}}
}

// QuestionRequestID prefers the upstream question id, then tool call id, then
// the caller's fallback.
func QuestionRequestID(ev *cortexsession.Event, fallback string) string {
	if ev != nil && strings.TrimSpace(ev.QuestionID) != "" {
		return ev.QuestionID
	}
	if ev != nil && strings.TrimSpace(ev.ToolCallID) != "" {
		return ev.ToolCallID
	}
	return fallback
}

// QuestionResultHasAnswers reports whether a question tool result carries
// answers (as opposed to the legacy sentinel).
func QuestionResultHasAnswers(out any) bool {
	raw := questionResultJSON(out)
	if raw == nil {
		return false
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return false
	}
	_, ok := m["answers"]
	return ok
}

// QuestionResultDeclined reports whether every answer is the decline sentinel.
func QuestionResultDeclined(out any) bool {
	raw := questionResultJSON(out)
	if raw == nil {
		return false
	}
	var m struct {
		Answers map[string][]string `json:"answers"`
	}
	if json.Unmarshal(raw, &m) != nil || len(m.Answers) == 0 {
		return false
	}
	for _, values := range m.Answers {
		if len(values) == 0 {
			return false
		}
		for _, v := range values {
			if v != QuestionDeclinedAnswer {
				return false
			}
		}
	}
	return true
}

// MarshalQuestionDeclined is the normalized tool-part result for a decline.
func MarshalQuestionDeclined() string { return `{"declined":true}` }

// MarshalQuestionAnswers is the tool-part result for an answered question.
// It wraps the map so the sentinel result and a real answer stay distinguishable.
func MarshalQuestionAnswers(answers map[string][]string) string {
	payload, err := json.Marshal(struct {
		Answers map[string][]string `json:"answers"`
	}{Answers: answers})
	if err != nil {
		return "{}"
	}
	return string(payload)
}

// ValidQuestionAnswers bounds answer size: 1-3 questions and 2-4 options are
// the normal shape, so much larger payloads are abnormal clients.
func ValidQuestionAnswers(answers map[string][]string) bool {
	if len(answers) > 10 {
		return false
	}
	total := 0
	for _, values := range answers {
		total += len(values)
		if total > 50 {
			return false
		}
		for _, v := range values {
			if utf8.RuneCountInString(v) > 4000 {
				return false
			}
		}
	}
	return true
}

// DeclinedQuestionAnswers fills every question with the decline sentinel.
// cortex requires answers keyed by question id; an empty map would look like
// "skipped" and the model could not tell it apart from a broken client.
func DeclinedQuestionAnswers(questions []AgentQuestion) map[string][]string {
	out := make(map[string][]string, len(questions))
	if len(questions) == 0 {
		out[SynthesizedQuestionID] = []string{QuestionDeclinedAnswer}
		return out
	}
	for _, q := range questions {
		id := q.ID
		if id == "" {
			id = SynthesizedQuestionID
		}
		out[id] = []string{QuestionDeclinedAnswer}
	}
	return out
}

// FormatQuestionAnswer renders structured answers as text for dino's
// AnswerQuestion, which still accepts a single string.
func FormatQuestionAnswer(questions []AgentQuestion, answers map[string][]string) string {
	if len(questions) == 0 {
		keys := make([]string, 0, len(answers))
		for key := range answers {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, key := range keys {
			parts = append(parts, strings.Join(answers[key], "、"))
		}
		return strings.Join(parts, "\n")
	}
	lines := make([]string, 0, len(questions))
	for _, q := range questions {
		values := answers[q.ID]
		if len(values) == 0 {
			continue
		}
		lines = append(lines, q.Question+": "+strings.Join(values, "、"))
	}
	return strings.Join(lines, "\n")
}

// QuestionAnswerPayload returns the answers to inject and the tool-part
// result. Decline wins over answers so a half-written draft cannot turn an
// explicit rejection into a normal answer.
func QuestionAnswerPayload(questions []AgentQuestion, answers map[string][]string, declined bool) (map[string][]string, string) {
	if declined {
		return DeclinedQuestionAnswers(questions), MarshalQuestionDeclined()
	}
	return answers, MarshalQuestionAnswers(answers)
}

func questionResultJSON(out any) []byte {
	if out == nil {
		return nil
	}
	switch v := out.(type) {
	case string:
		return []byte(v)
	case []byte:
		return v
	default:
		b, err := json.Marshal(out)
		if err != nil {
			return nil
		}
		return b
	}
}
