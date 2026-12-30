package responses

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
)

// compact.go preserves the surrounding Responses document while translating
// only compaction items, their replay blocks and the summary turn.

type compactItem struct {
	Type      string            `json:"type"`
	ID        string            `json:"id"`
	Status    string            `json:"status"`
	Encrypted string            `json:"encrypted_content"`
	Summary   []wireSummaryText `json:"summary,omitzero"`
}

// EncodeSummaryTurn appends a non-persistent user turn to the original
// history. Caller-owned tool identities and unknown metadata pass unchanged.
func EncodeSummaryTurn(body []byte, turn ir.Message) ([]byte, error) {
	doc, err := wirejson.ParseOrderedObject(body)
	if err != nil {
		return nil, err
	}
	input, _ := doc.Find("input")
	var items []jsontext.Value
	switch input.Kind() {
	case '[':
		items, err = wirejson.ParseRawArray(input)
	case '{':
		items = []jsontext.Value{input}
	case '"':
		text, _ := doc.String("input")
		var msg jsontext.Value
		msg, err = summaryMessage(text)
		items = []jsontext.Value{msg}
	case 0, 'n':
	default:
		return nil, errors.New("compact input must be a string, object, or array")
	}
	if err != nil {
		return nil, err
	}
	msg, err := encodeSummaryMessage(turn)
	if err != nil {
		return nil, err
	}
	raw, err := wirejson.EncodeRawArray(append(items, msg))
	if err != nil {
		return nil, err
	}
	doc = doc.Set("input", raw)
	doc = doc.Set("include", jsontext.Value(`["reasoning.encrypted_content"]`))
	doc = doc.Set("store", jsontext.Value("false")).Set("stream", jsontext.Value("false"))
	if tools, _ := doc.Find("tools"); tools.Kind() == '[' {
		entries, err := wirejson.ParseRawArray(tools)
		if err != nil {
			return nil, err
		}
		if len(entries) > 0 {
			doc = doc.SetString("tool_choice", "none")
		}
	}
	return doc.Encode()
}

func summaryMessage(text string) (jsontext.Value, error) {
	return encodeSummaryMessage(ir.Message{Role: ir.RoleUser, Parts: []ir.Part{{Kind: ir.PartText, Text: text}}})
}

func encodeSummaryMessage(msg ir.Message) (jsontext.Value, error) {
	var losses []ir.Loss
	item, ok, err := encodeNonAssistantMessageItem(0, msg, "messages[0]", &losses)
	if err != nil {
		return nil, err
	}
	if !ok || len(losses) > 0 {
		return nil, errors.New("cannot encode compact summary message")
	}
	return item.raw, nil
}

// ReplayCompactions keeps unrelated items in their original order. The
// converter supplies the target's visible replay treatment.
func ReplayCompactions(body []byte, expand func(ir.Reasoning) []ir.Part) ([]byte, error) {
	root, err := wirejson.ParseOrderedObject(body)
	if err != nil {
		return nil, err
	}
	input, _ := root.Find("input")
	if input.Kind() != '[' {
		return body, nil
	}
	items, err := wirejson.ParseRawArray(input)
	if err != nil {
		return nil, err
	}
	var rewritten []jsontext.Value
	start := 0
	for i, raw := range items {
		if raw.Kind() != '{' {
			continue
		}
		var tag struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(raw, &tag) != nil || !openai.IsCompactionItemType(tag.Type) {
			continue
		}
		var item compactItem
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, err
		}
		summary := ir.Reasoning{Summary: true}
		if token := strings.TrimSpace(item.Encrypted); token != "" {
			summary.Token = &ir.ReplayToken{Data: token}
		}
		for _, seg := range item.Summary {
			if s := strings.TrimSpace(seg.Text); s != "" {
				summary.Segments = append(summary.Segments, s)
			}
		}
		rewritten = append(rewritten, items[start:i]...)
		start = i + 1
		for _, p := range expand(summary) {
			var encoded jsontext.Value
			switch p.Kind {
			case ir.PartReasoning:
				encoded, err = marshalDeterministic(wireReasoningItem{Type: "reasoning", EncryptedContent: p.Reasoning.Token.Data, Summary: []wireSummaryText{}})
			case ir.PartText:
				encoded, err = summaryMessage(p.Text)
			default:
				return nil, errors.New("invalid compact replay part")
			}
			if err != nil {
				return nil, err
			}
			rewritten = append(rewritten, encoded)
		}
	}
	if start == 0 {
		return body, nil
	}
	input, err = wirejson.EncodeRawArray(append(rewritten, items[start:]...))
	if err != nil {
		return nil, err
	}
	return root.Set("input", input).Encode()
}

// EncodeCompact replaces only the output and status. The tool run's model,
// native usage, extensions and number literals remain on the original envelope.
func EncodeCompact(body []byte, summary ir.Reasoning, id string) ([]byte, error) {
	if summary.Token == nil || summary.Token.Data == "" {
		return nil, errors.New("response has no reasoning.encrypted_content")
	}
	doc, err := wirejson.ParseOrderedObject(body)
	if err != nil {
		return nil, err
	}
	item := compactItem{ID: id, Type: "compaction", Status: "completed", Encrypted: summary.Token.Data}
	if len(summary.Segments) > 0 {
		item.Summary = []wireSummaryText{{Type: "summary_text", Text: strings.Join(summary.Segments, "\n")}}
	}
	raw, err := marshalDeterministic([]compactItem{item})
	if err != nil {
		return nil, err
	}
	return doc.Set("output", raw).SetString("status", "completed").Delete("output_text").Encode()
}
