package protocol

import (
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
)

// image_data.go lets image codecs write a base64 JSON field directly from
// borrowed bytes. Already-encoded inputs stay in their original spelling.

// ImageData holds one of the two representations of an inline media field.
type ImageData struct {
	Encoded string // encoded wire value
	Bytes   []byte // decoded image borrowed from the exchange
}

// IsZero lets omitzero skip absent base64 fields on URL-only replies.
func (d ImageData) IsZero() bool { return d.Encoded == "" && len(d.Bytes) == 0 }

// MarshalJSONTo appends Base64 to the encoder without building a large string.
func (d ImageData) MarshalJSONTo(enc *jsontext.Encoder) error {
	if len(d.Bytes) > 0 {
		return json.MarshalEncode(enc, d.Bytes)
	}
	return enc.WriteToken(jsontext.String(d.Encoded))
}

// UnmarshalJSONFrom leaves decoding and size enforcement to the image reader.
func (d *ImageData) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	d.Bytes = nil
	return json.UnmarshalDecode(dec, &d.Encoded)
}

// DataURL builds a URL only when explicitly requested by a client.
func (d ImageData) DataURL(mime string) string {
	prefix := "data:" + mime + ";base64,"
	if len(d.Bytes) == 0 {
		return prefix + d.Encoded
	}
	b := make([]byte, len(prefix), len(prefix)+base64.StdEncoding.EncodedLen(len(d.Bytes)))
	copy(b, prefix)
	return string(base64.StdEncoding.AppendEncode(b, d.Bytes))
}
