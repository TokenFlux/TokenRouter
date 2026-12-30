package convert

import (
	"errors"
	"fmt"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/responses"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// compact.go defines one summary round trip through a Responses endpoint.
// The native tool and request envelope are preserved on both sides.

// CompactRequest builds the synthetic summary turn after tool adaptation.
func CompactRequest(body []byte, prompt string) ([]byte, error) {
	turn := ir.Message{Role: ir.RoleUser, Parts: []ir.Part{{Kind: ir.PartText, Text: prompt}}}
	return responses.EncodeSummaryTurn(body, turn)
}

// CompactReplay restores the encrypted state before its visible context.
// Non-compaction items keep their original position and wire representation.
func CompactReplay(body []byte) ([]byte, error) {
	return responses.ReplayCompactions(body, func(summary ir.Reasoning) []ir.Part {
		var parts []ir.Part
		if summary.Token != nil {
			parts = append(parts, ir.Part{Kind: ir.PartReasoning, Reasoning: &ir.Reasoning{Token: summary.Token}})
		}
		if len(summary.Segments) > 0 {
			text := "<conversation_summary>\n" + strings.Join(summary.Segments, "\n") + "\n</conversation_summary>"
			parts = append(parts, ir.Part{Kind: ir.PartText, Text: text})
		}
		return parts
	})
}

// CompactResponse retains the last usable ciphertext and ordered assistant
// text. Plaintext alone cannot resume a compacted conversation.
// @project-doc docs/architecture/protocol_conversion.md#special_operations
func CompactResponse(body []byte, newID func() string) ([]byte, []ir.Loss, error) {
	resp, err := responses.DecodeResponse(body)
	if err != nil {
		return nil, nil, err
	}
	var losses []ir.Loss
	summary := ir.Reasoning{Summary: true}
	last := -1
	for i, p := range resp.Parts {
		switch p.Kind {
		case ir.PartText:
			if text := strings.TrimSpace(p.Text); text != "" {
				summary.Segments = append(summary.Segments, text)
			}
		case ir.PartReasoning:
			if t := p.Reasoning.Token; t != nil && strings.TrimSpace(t.Data) != "" {
				if last >= 0 {
					losses = append(losses, ir.Loss{Kind: ir.LossReplayTokenDropped, Path: fmt.Sprintf("parts[%d].reasoning.token", last)})
				}
				summary.Token = &ir.ReplayToken{Data: strings.TrimSpace(t.Data)}
				last = i
			}
		}
	}
	if summary.Token == nil {
		return nil, nil, errors.New("response has no reasoning.encrypted_content")
	}
	if newID == nil {
		return nil, nil, errors.New("missing compact ID generator")
	}
	result, err := responses.EncodeCompact(body, summary, "cmp_"+strings.ReplaceAll(newID(), "-", ""))
	return result, losses, err
}
