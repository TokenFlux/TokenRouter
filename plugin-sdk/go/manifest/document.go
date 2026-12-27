package manifest

import (
	"bytes"
	"errors"
	"strings"

	"golang.org/x/net/html"
)

// document.go validates the insertion point shared by the publisher and host.
// Keeping source bytes intact preserves bundled script hashes and formatting.

const (
	// MaxFrontendBytes caps the shared browser tree across all application and component entries.
	MaxFrontendBytes = 32 << 20
	// MaxDocumentBytes bounds the HTML shell that must be validated before serving.
	MaxDocumentBytes = 1 << 20
)

// DocumentHead returns the byte immediately after an explicit opening head tag.
// The host owns the base element so relative assets survive site path changes.
func DocumentHead(data []byte) (int, error) {
	if len(data) > MaxDocumentBytes {
		return 0, errors.New("standalone document exceeds 1 MiB")
	}
	tokens := html.NewTokenizer(bytes.NewReader(data))
	offset, head := 0, 0
	for {
		kind := tokens.Next()
		if kind == html.ErrorToken {
			break
		}
		offset += len(tokens.Raw())
		if kind != html.StartTagToken && kind != html.SelfClosingTagToken {
			continue
		}
		tag, _ := tokens.TagName()
		switch strings.ToLower(string(tag)) {
		case "base":
			return 0, errors.New("standalone document must use the host asset base")
		case "head":
			if head != 0 || kind != html.StartTagToken {
				return 0, errors.New("invalid standalone head element")
			}
			head = offset
		}
	}
	if head == 0 {
		return 0, errors.New("standalone document requires a head element")
	}
	return head, nil
}
