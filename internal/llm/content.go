package llm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// flexString decodes the two wire shapes OpenAI-compatible backends use for
// message and delta content: a plain JSON string, or an array of content
// parts (`[{"type":"text","text":"…"}]`). The OpenAI chat format allows both
// and providers differ — z-ai's GLM models behind OpenRouter, for one, return
// plain text replies as a content-parts array, which used to fail the whole
// call with `json: cannot unmarshal array into … message.content of type
// string` (reported by every usage routed to such a provider).
//
// Part elements without a text field (image_url, refusal, tool calls, …)
// contribute nothing; unknown shapes surface as a decode error instead of
// silently turning into an empty answer.
type flexString string

func (f *flexString) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || string(data) == "null" {
		*f = ""
		return nil
	}
	switch data[0] {
	case '"': // plain string content — the common shape
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		*f = flexString(s)
		return nil
	case '[': // array of content parts
		var parts []json.RawMessage
		if err := json.Unmarshal(data, &parts); err != nil {
			return err
		}
		var sb strings.Builder
		for _, part := range parts {
			s, err := contentPartText(part)
			if err != nil {
				return err
			}
			sb.WriteString(s)
		}
		*f = flexString(sb.String())
		return nil
	}
	return fmt.Errorf("unsupported content: %s", previewJSON(data))
}

// contentPartText decodes one element of a content-parts array. The
// canonical shape is {"type":"text","text":"…"}; some gateways emit bare
// strings or untyped objects with a text field. Parts that carry no text
// (images, refusals, …) yield "" — only their text field is ever read, so
// no other part type can smuggle content in or break the decode.
func contentPartText(part json.RawMessage) (string, error) {
	part = bytes.TrimSpace(part)
	if len(part) == 0 || string(part) == "null" {
		return "", nil
	}
	switch part[0] {
	case '"':
		var s string
		if err := json.Unmarshal(part, &s); err != nil {
			return "", err
		}
		return s, nil
	case '{':
		var obj struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(part, &obj); err != nil {
			return "", err
		}
		return obj.Text, nil
	}
	return "", fmt.Errorf("unsupported content part: %s", previewJSON(part))
}

// previewJSON renders raw JSON for an error message, capped so a huge
// content blob cannot flood logs.
func previewJSON(data []byte) string {
	const maxRunes = 120
	runes := []rune(string(data))
	if len(runes) <= maxRunes {
		return string(runes)
	}
	return string(runes[:maxRunes]) + "…"
}
