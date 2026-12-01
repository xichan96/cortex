package fork

import (
	"encoding/base64"
	"encoding/json"
	"strings"
)

// Anchor user messages are written back as a memory row in the same format
// session's memory adapter uses. These helpers keep that format local instead of
// importing a session/protocol package.
const (
	partTypeText  = "text"
	partTypeImage = "image"
	// thinkingPrefix marks an invisible text part. Thinking is stripped from
	// authoritative bodies while keeping the remaining part order.
	thinkingPrefix = "\x00thinking\x00"
)

// protocolPart is the subset of the protocol part JSON fork needs. Tool-call
// and card parts are irrelevant to the synthetic user context and are ignored.
type protocolPart struct {
	Idx     int    `json:"idx"`
	Type    string `json:"type"`
	Content string `json:"content"`
}

// inputPart is one element of the memory row's parts column / Input wrapper.
// Maps are used (rather than structs) to match the upstream serialization,
// which is also map-based.
type inputPart map[string]interface{}

// unrollParts parses stored protocol parts, drops thinking parts, and renumbers
// the remaining parts. Broken or empty JSON degrades to no parts.
func unrollParts(raw string) []protocolPart {
	if raw == "" {
		return []protocolPart{}
	}
	parsed := make([]protocolPart, 0)
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil || parsed == nil {
		return []protocolPart{}
	}
	out := make([]protocolPart, 0, len(parsed))
	for _, part := range parsed {
		if part.Type == partTypeText && strings.HasPrefix(part.Content, thinkingPrefix) {
			continue
		}
		part.Idx = len(out)
		out = append(out, part)
	}
	return out
}

// contentOfParts concatenates visible text parts.
func contentOfParts(parts []protocolPart) string {
	var b strings.Builder
	for _, part := range parts {
		if part.Type == partTypeText {
			b.WriteString(part.Content)
		}
	}
	return b.String()
}

// protocolPartsToInput converts protocol parts to model input parts. Only text
// and inline image data URLs are model input; tool calls and cards are
// server-side artifacts.
func protocolPartsToInput(parts []protocolPart) []inputPart {
	out := make([]inputPart, 0, len(parts))
	for _, part := range parts {
		switch part.Type {
		case partTypeText:
			if part.Content != "" {
				out = append(out, inputPart{"type": "text", "text": part.Content})
			}
		case partTypeImage:
			if data, mime, ok := parseImageDataURL(part.Content); ok {
				out = append(out, inputPart{
					"type": "image_data",
					"image_data": map[string]interface{}{
						"data":      data,
						"mime_type": mime,
					},
				})
			}
		}
	}
	return out
}

// serializeInputParts renders the memory row's parts column. Empty parts
// serialize to an empty string (the upstream contract for "no parts").
func serializeInputParts(parts []inputPart) (string, error) {
	if len(parts) == 0 {
		return "", nil
	}
	encoded, err := json.Marshal(parts)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

// wrapInputContent reproduces session's memoryAdapter.SaveContext wrapper:
//
//	Input: {"input":"...","role":"user","parts":[...]}
//
// A role is always written (defaulting to "user"), matching upstream.
func wrapInputContent(text, role string, parts []inputPart) (string, error) {
	if role == "" {
		role = "user"
	}
	serializedParts := ""
	if len(parts) > 0 {
		encoded, err := serializeInputParts(parts)
		if err != nil {
			return "", err
		}
		serializedParts = encoded
	}
	var wrap struct {
		Input string          `json:"input"`
		Role  string          `json:"role,omitempty"`
		Parts json.RawMessage `json:"parts,omitempty"`
	}
	wrap.Input = text
	wrap.Role = role
	if serializedParts != "" {
		wrap.Parts = json.RawMessage(serializedParts)
	}
	encoded, err := json.Marshal(wrap)
	if err != nil {
		return "", err
	}
	return "Input: " + string(encoded), nil
}

// parseImageDataURL accepts only inline base64 image data URLs, because the
// model cannot reach internal object-storage URLs.
func parseImageDataURL(raw string) ([]byte, string, bool) {
	const (
		prefix    = "data:"
		b64Suffix = ";base64"
	)
	if !strings.HasPrefix(raw, prefix) {
		return nil, "", false
	}
	comma := strings.IndexByte(raw, ',')
	if comma < 0 {
		return nil, "", false
	}
	meta := raw[len(prefix):comma]
	if !strings.HasSuffix(meta, b64Suffix) {
		return nil, "", false
	}
	mime := strings.TrimSuffix(meta, b64Suffix)
	if !strings.HasPrefix(mime, "image/") {
		return nil, "", false
	}
	data, err := base64.StdEncoding.DecodeString(raw[comma+1:])
	if err != nil || len(data) == 0 {
		return nil, "", false
	}
	return data, mime, true
}
