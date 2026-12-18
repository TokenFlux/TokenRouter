package image

import (
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/creative"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// creative.go rebuilds the semantic image request from the queued payload.
// Source bytes remain borrowed and no provider choice is made at this boundary.

// ConstructIR restores transient references and the saved defaults of queued
// tasks. Protocol choice and model mapping are deferred until provider selection.
func ConstructIR(run creative.CreativeRun, payload creative.CreativeRunPayload) *ir.Request {
	media := func(source creative.CreativeInputImage) *ir.Media {
		return &ir.Media{Type: ir.MediaImage, Source: ir.MediaSourceBytes, MIME: requeststate.FirstNonEmpty(source.Mime, "image/png"), Bytes: source.Bytes}
	}
	options := &ir.ImageOptions{
		Operation:         requeststate.FirstNonEmpty(run.Operation, payload.Operation),
		N:                 1,
		Size:              requeststate.FirstNonEmpty(payload.ImageSize, run.ImageSize),
		AspectRatio:       requeststate.FirstNonEmpty(payload.AspectRatio, run.AspectRatio),
		OutputFormat:      ResolveRequestedOutputFormat(run, payload),
		OutputCompression: payload.OutputCompression,
		Quality:           payload.Quality,
		Complexity:        payload.Complexity,
		Style:             payload.Style,
		Background:        payload.Background,
		InputFidelity:     payload.InputFidelity,
		ThinkingLevel:     payload.ThinkingLevel,
	}
	if run.FrameCount > 0 && options.OutputFormat == "gif" {
		options.FrameCount = new(run.FrameCount)
		options.FrameDurationMS = new(run.FrameDurationMS)
	}
	parts := make([]ir.Part, 1, len(payload.Sources)+1)
	parts[0] = ir.Part{Kind: ir.PartText, Text: payload.Prompt}
	for _, source := range payload.Sources {
		parts = append(parts, ir.Part{Kind: ir.PartMedia, Media: media(source)})
	}
	if payload.Mask != nil {
		options.Mask = media(*payload.Mask)
	}
	return &ir.Request{
		Model:    requeststate.FirstNonEmpty(run.RequestedModel, run.Model),
		Image:    options,
		Messages: []ir.Message{{Role: ir.RoleUser, Parts: parts}},
	}
}

// ResolveRequestedOutputFormat returns the normalized lowercase output format
// ("png", "jpeg", "webp", or "gif") from payload or run MIME metadata.
func ResolveRequestedOutputFormat(run creative.CreativeRun, payload creative.CreativeRunPayload) string {
	if format := strings.ToLower(strings.TrimSpace(payload.OutputFormat)); format != "" {
		if format == "jpg" {
			return "jpeg"
		}
		return format
	}
	return creative.OutputFormatFromMIME(run.ResponseMIMEType)
}
