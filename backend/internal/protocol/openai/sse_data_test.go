package openai

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestSSEDataBytes matches the text reader on physical line boundaries and
// verifies that only the one-line case borrows the source buffer.
func TestSSEDataBytes(t *testing.T) {
	for _, body := range []string{
		"event: response.completed\r\ndata:   {\"id\":1} \r\n\r\n",
		"data: {\"id\":\ndata:\t2}\n\n",
		"data: {\"id\":1}\ndata: {\"id\":2}\n\ndata: [DONE]\n\n",
		"data:\n: pulse\ndata: true\n\ndata: null",
		"data: invalid\n\ndata:\t[DONE]\n\n",
	} {
		var want, got []string
		ForEachSSEDataPayload(body, func(data []byte) { want = append(want, string(data)) })
		var a SSEDataAccumulator
		record := func(data []byte) { got = append(got, string(data)) }
		for line := range bytes.SplitSeq([]byte(body), []byte("\n")) {
			a.AddBytes(line, record)
		}
		a.Flush(record)
		require.Equal(t, want, got)
		require.Nil(t, a.first)
	}
	var a SSEDataAccumulator
	src := []byte("data: received")
	calls := 0
	verify := func(data []byte) { calls++; require.Same(t, &src[6], &data[0]) }
	a.AddBytes(src, verify)
	a.Flush(nil)
	require.Zero(t, calls)
	a.Flush(verify)
	require.Equal(t, 1, calls)
}
