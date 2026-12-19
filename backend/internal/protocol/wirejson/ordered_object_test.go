package wirejson

import (
	"encoding/json/jsontext"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestOrderedObjectRoundTripAndMutation verifies encounter-order retention,
// 64-bit integer precision, unescaped HTML characters, in-place replacement,
// deletion, append ordering, non-aliasing mutation, and invalid UTF-8 handling.
func TestOrderedObjectRoundTripAndMutation(t *testing.T) {
	raw := []byte(`{"z":9007199254740993,"model":"claude","html":"<tag>&val</tag>","a":1.00}`)
	obj, err := ParseOrderedObject(raw)
	require.NoError(t, err)
	require.Len(t, obj, 4)

	// Mutating the source buffer must not affect cloned member values.
	raw[5] = '0'
	val, ok := obj.Find("z")
	require.True(t, ok)
	require.Equal(t, "9007199254740993", string(val))

	s, ok := obj.String("html")
	require.True(t, ok)
	require.Equal(t, "<tag>&val</tag>", s)
	_, ok = obj.String("z")
	require.False(t, ok)

	updated := obj.Delete("model").SetString("anthropic_version", "vertex-2023-10-16").Set("z", jsontext.Value("9007199254740995"))
	// Original object remains unchanged.
	origModel, ok := obj.String("model")
	require.True(t, ok)
	require.Equal(t, "claude", origModel)

	encoded, err := updated.Encode()
	require.NoError(t, err)
	require.Equal(t, `{"z":9007199254740995,"html":"<tag>&val</tag>","a":1.00,"anthropic_version":"vertex-2023-10-16"}`, string(encoded))

	// Invalid UTF-8 bytes are preserved by default and rejected when disabled.
	badUTF8 := append([]byte(`{"msg":"hi `), 0xff, '"', '}')
	parsedBad, err := ParseOrderedObject(badUTF8)
	require.NoError(t, err)
	msg, ok := parsedBad.String("msg")
	require.True(t, ok)
	require.Contains(t, msg, "hi ")
	_, err = ParseOrderedObject(badUTF8, jsontext.AllowInvalidUTF8(false))
	require.Error(t, err)
}

// TestOrderedObjectValidationAndDuplicates checks duplicate-key rejection by
// default, opt-in duplicate retention with last-wins lookup and deduplicating
// Set, non-object/trailing-token errors, and raw array round-trips.
func TestOrderedObjectValidationAndDuplicates(t *testing.T) {
	for _, bad := range []string{"", "null", "[]", `"str"`, `{bad}`, `{"a":1} {"b":2}`, `{"a":1,"a":2}`} {
		_, err := ParseOrderedObject([]byte(bad))
		require.Error(t, err, "input %q", bad)
	}

	dupObj, err := ParseOrderedObject([]byte(`{"k":"first","other":1,"k":"second"}`), jsontext.AllowDuplicateNames(true))
	require.NoError(t, err)
	require.Equal(t, 2, dupObj.IndexLast("k"))
	require.Equal(t, -1, dupObj.IndexLast("missing"))
	first, ok := dupObj.String("k")
	require.True(t, ok)
	require.Equal(t, "first", first)
	last, ok := dupObj.LastString("k")
	require.True(t, ok)
	require.Equal(t, "second", last)

	deduped := dupObj.SetString("k", "only")
	enc, err := deduped.Encode()
	require.NoError(t, err)
	require.Equal(t, `{"k":"only","other":1}`, string(enc))

	elems, err := ParseRawArray([]byte(`[1, 9007199254740993, {"b":2,"a":1}]`))
	require.NoError(t, err)
	require.Len(t, elems, 3)
	arrBytes, err := EncodeRawArray(elems)
	require.NoError(t, err)
	require.Equal(t, `[1,9007199254740993,{"b":2,"a":1}]`, string(arrBytes))

	emptyArr, err := EncodeRawArray(nil)
	require.NoError(t, err)
	require.Equal(t, `[]`, string(emptyArr))

	for _, badArr := range []string{"", "null", "{}", `[1] [2]`} {
		_, err := ParseRawArray([]byte(badArr))
		require.Error(t, err, "array %q", badArr)
	}
}
