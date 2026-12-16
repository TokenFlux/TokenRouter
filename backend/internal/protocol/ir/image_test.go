package ir

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// image_test.go verifies that multipart payloads stay borrowed, masks are
// distinct from references and edits never reuse a private thought image.

func TestImageCloneAndEssence(t *testing.T) {
	src := &Media{Type: MediaImage, Source: MediaSourceBytes, Bytes: []byte("source")}
	req := &Request{
		Image:    &ImageOptions{Operation: "inpaint", Mask: &Media{Type: MediaImage, Source: MediaSourceBytes, Bytes: []byte("mask")}, OutputCompression: new(0)},
		Messages: []Message{{Role: RoleUser, Parts: []Part{{Kind: PartMedia, Media: src}}}},
	}
	require.NoError(t, Validate(req))
	cp := req.Clone()
	require.NotSame(t, req.Image.Mask, cp.Image.Mask)
	require.Same(t, &src.Bytes[0], &cp.Messages[0].Parts[0].Media.Bytes[0])
	*cp.Image.OutputCompression = 50
	require.Zero(t, *req.Image.OutputCompression)
	doc := Essence(req)
	require.Empty(t, doc.Image.Mask.Bytes)
	require.Len(t, doc.Image.Mask.Data, 64)
	require.NotEqual(t, doc.Image.Mask.Data, doc.Messages[0].Parts[0].Media.ContentHash)
	cp.Image.Mask = nil
	require.Error(t, Validate(cp))
	cp.Image.Operation = "edit"
	cp.Messages[0].Parts[0].Media.Data = "conflict"
	require.Error(t, Validate(cp))
}

func TestImageHistorySelection(t *testing.T) {
	media := func(s, stage string) Part {
		return Part{Kind: PartMedia, Media: &Media{Source: MediaSourceBase64, Data: s, Type: MediaImage, MIME: "image/png", Stage: stage}}
	}
	req := &Request{Image: &ImageOptions{Operation: "edit"}, Messages: []Message{
		{Role: RoleUser, Parts: []Part{{Kind: PartText, Text: "first"}, media("old", "")}},
		{Role: RoleAssistant, Parts: []Part{media("result", ""), media("private", ImageThought), media("unfinished", ImagePreview)}},
		{Role: RoleUser, Parts: []Part{{Kind: PartText, Text: "next"}}},
	}}
	prompt, refs := req.ImageInputs()
	require.Equal(t, "user: first\n\nuser: next", prompt)
	require.Len(t, refs, 1)
	require.Equal(t, "result", refs[0].Data)
	req.Messages[2].Parts = append(req.Messages[2].Parts, media("a", ""), media("b", ""))
	_, refs = req.ImageInputs()
	require.Len(t, refs, 2)
	require.Equal(t, "a", refs[0].Data)
	require.Equal(t, "b", refs[1].Data)
}
