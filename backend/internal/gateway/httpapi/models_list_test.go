package httpapi

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// models_list_test.go checks the encoded discovery limit against both arrays.

// TestModelListEncodedLimit crosses the limit with JSON escaping while the
// raw prompt alone still fits. The standard array must remain untouched.
func TestModelListEncodedLimit(t *testing.T) {
	for _, char := range []string{"x", "<"} {
		prompt := strings.Repeat(char, codexDiscoveryLimit/2)
		list := modelList{
			mode: automaticCodexCatalog, promptBytes: len(prompt),
			codex: []codexModel{{Slug: "coding", ModelMessages: codexModelMessages{Instructions: prompt}}},
		}
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		list.write(c, []gin.H{{"id": "coding"}})
		require.LessOrEqual(t, w.Body.Len(), codexDiscoveryLimit)
		require.Equal(t, "coding", gjson.GetBytes(w.Body.Bytes(), "data.0.id").String())
		require.Equal(t, char == "x", gjson.GetBytes(w.Body.Bytes(), "models").Exists())
	}
}
