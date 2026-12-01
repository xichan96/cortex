package parser

import "testing"

// FuzzJSONSchemaParserParse feeds arbitrary model output to the JSON schema
// parser. It must return an error, never panic or hang.
func FuzzJSONSchemaParserParse(f *testing.F) {
	for _, seed := range []string{
		`{"name":"a"}`,
		"```json\n{\"name\":\"a\"}\n```",
		`not json`,
		`{"name":`,
		"",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, output string) {
		p := NewJSONSchemaParser(map[string]interface{}{
			"type":       "object",
			"properties": map[string]interface{}{"name": map[string]interface{}{"type": "string"}},
		})
		_, _ = p.Parse(output)
	})
}
