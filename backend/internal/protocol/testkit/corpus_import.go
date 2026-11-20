package testkit

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// corpus_import.go sanitizes raw clientlab captures for corpus import and
// verifies committed corpus trees against secret leaks, unredacted headers, and
// size budgets. Raw captures written to testdata/corpus/_incoming can contain
// live bearer tokens, developer email addresses, local home directory paths,
// and multi-megabyte inline images that must never enter version control.
//
// Import strips raw HTTP headers down to four protocol metadata keys on
// meta.json, replaces inline base64 media with a tiny valid 1x1 PNG payload,
// scrubs secret, email, and home-directory patterns across JSON and SSE payloads,
// and rejects individual files larger than 512 KiB. Verification enforces the
// same secret and per-file rules plus a 15 MiB total corpus ceiling.

const (
	// MaxCorpusFileBytes caps each sanitized corpus file at 512 KiB so oversized
	// multi-turn transcripts are trimmed before import.
	MaxCorpusFileBytes = 512 * 1024

	// MaxCorpusTotalBytes caps the entire committed corpus tree at 15 MiB.
	MaxCorpusTotalBytes = 15 * 1024 * 1024

	// SyntheticPNGDataBase64 is a valid 68-byte 1x1 transparent PNG encoded in
	// standard base64 used to replace large captured base64 media payloads.
	SyntheticPNGDataBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="

	// RedactedKeyPlaceholder, RedactedEmailPlaceholder, and RedactedHomePlaceholder
	// replace scrubbed secrets, email addresses, and user home directories.
	RedactedKeyPlaceholder   = "<REDACTED_KEY>"
	RedactedEmailPlaceholder = "user@example.com"
	RedactedHomePlaceholder  = "/home/user"
)

var (
	// ErrCorpusFileTooLarge reports that a corpus payload exceeds MaxCorpusFileBytes.
	ErrCorpusFileTooLarge = errors.New("corpus file exceeds 512 KiB limit; trim conversation history before importing")

	// ErrCorpusTotalTooLarge reports that total committed corpus size exceeds MaxCorpusTotalBytes.
	ErrCorpusTotalTooLarge = errors.New("total corpus size exceeds 15 MB limit")

	// allowlistedMetaHeaders lists the only four lowercase HTTP header names
	// permitted in CorpusMeta.Headers.
	allowlistedMetaHeaders = map[string]bool{
		"user-agent":        true,
		"anthropic-beta":    true,
		"anthropic-version": true,
		"openai-beta":       true,
	}

	// secretValuePatterns match live API keys, bearer credentials, cloud access
	// keys, and private key blocks during both sanitization and verification.
	secretValuePatterns = buildSecretValuePatterns()

	// credentialFieldPattern matches JSON string properties whose key names an
	// authorization header or API secret.
	credentialFieldPattern = regexp.MustCompile(`(?i)("(?P<k>api[-_]?key|x-api-key|authorization|access[-_]?token|refresh[-_]?token|client[-_]?secret)"\s*:\s*")([^"]+)(")`)

	// dataURLBase64Pattern matches inline base64 data URLs inside JSON strings.
	dataURLBase64Pattern = regexp.MustCompile(`data:([a-zA-Z0-9.+/-]+);base64,[A-Za-z0-9+/=_-]{16,}`)

	// emailPattern matches standard email addresses for deterministic replacement.
	emailPattern = regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b`)

	// unixHomePattern, winSlashHomePattern, winBackslashHomePattern, and
	// winEscapedHomePattern match macOS, Linux, and Windows user home directory
	// prefixes in both decoded strings and raw JSON-escaped SSE text.
	unixHomePattern         = regexp.MustCompile(`(?:/Users|/home)/[A-Za-z0-9._-]+`)
	winSlashHomePattern     = regexp.MustCompile(`[A-Za-z]:/Users/[A-Za-z0-9._-]+`)
	winBackslashHomePattern = regexp.MustCompile(`[A-Za-z]:\\Users\\[A-Za-z0-9._-]+`)
	winEscapedHomePattern   = regexp.MustCompile(`[A-Za-z]:\\\\Users\\\\[A-Za-z0-9._-]+`)
)

// IncomingCapture describes a single raw capture bundle JSON file written to
// _incoming/ when recording a client request or upstream stream.
type IncomingCapture struct {
	Meta        CorpusMeta        `json:"meta"`                  // capture metadata and raw headers
	RawHeaders  map[string]string `json:"raw_headers,omitzero"`  // optional full request headers to filter
	Turn        int               `json:"turn,omitzero"`         // one-based turn number
	RequestBody jsontext.Value    `json:"request_body,omitzero"` // raw client request JSON
	UpstreamSSE string            `json:"upstream_sse,omitzero"` // raw upstream SSE text
}

// ImportReport summarizes destination file paths and verified byte totals after ImportCorpusDir.
type ImportReport struct {
	ImportedFiles []string // slash-separated paths written under destDir
	TotalBytes    int64    // verified byte count across destDir after import
}

// VerifyReport summarizes files and total bytes checked by VerifyCorpusDir.
type VerifyReport struct {
	CheckedFiles int   // number of non-ignored files validated
	TotalBytes   int64 // cumulative byte size across checked files
}

// buildSecretValuePatterns compiles the regular expression table for API keys
// and tokens so package initialization avoids inline function literals.
func buildSecretValuePatterns() []*regexp.Regexp {
	return []*regexp.Regexp{
		regexp.MustCompile(`sk-ant-[A-Za-z0-9_-]{12,}`),
		regexp.MustCompile(`sk-proj-[A-Za-z0-9_-]{12,}`),
		regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}\b`),
		regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{30,}\b`),
		regexp.MustCompile(`\bxai-[A-Za-z0-9_-]{16,}\b`),
		regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}\b`),
		regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{16,}\b`),
		regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
		regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]{16,}`),
		regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY-----`),
	}
}

// FilterMetaHeaders extracts only user-agent, anthropic-beta, anthropic-version,
// and openai-beta from rawHeaders in lowercase form with scrubbed values.
// Empty inputs or maps containing no allowlisted keys return nil.
func FilterMetaHeaders(rawHeaders map[string]string) map[string]string {
	if len(rawHeaders) == 0 {
		return nil
	}
	var filtered map[string]string
	for k, v := range rawHeaders {
		lower := strings.ToLower(strings.TrimSpace(k))
		if !allowlistedMetaHeaders[lower] {
			continue
		}
		trimmed := strings.TrimSpace(scrubString(v))
		if trimmed == "" {
			continue
		}
		if filtered == nil {
			filtered = make(map[string]string)
		}
		filtered[lower] = trimmed
	}
	return filtered
}

// SanitizeJSONPayload replaces inline base64 attachments with a compact synthetic
// PNG, scrubs secrets, emails, and home paths across all JSON strings, and
// enforces MaxCorpusFileBytes. Payloads that exceed 512 KiB after sanitization
// return ErrCorpusFileTooLarge so callers trim multi-turn history first.
func SanitizeJSONPayload(raw []byte) ([]byte, error) {
	node, err := parseJSONNode(raw, true)
	if err != nil {
		return nil, fmt.Errorf("invalid JSON payload: %w", err)
	}
	sanitizeJSONNode(&node, "")

	var buf bytes.Buffer
	enc := jsontext.NewEncoder(&buf, jsontext.AllowInvalidUTF8(true), jsontext.WithIndent("  "))
	if err := writeSanitizedNode(enc, node); err != nil {
		return nil, err
	}
	out := buf.Bytes()
	if len(out) == 0 || out[len(out)-1] != '\n' {
		out = append(out, '\n')
	}
	if len(out) > MaxCorpusFileBytes {
		return nil, fmt.Errorf("%w (%d bytes)", ErrCorpusFileTooLarge, len(out))
	}
	return out, nil
}

// SanitizeSSEPayload scrubs secrets, emails, home paths, and inline base64 media
// inside SSE lines while preserving original CRLF or LF line endings and
// trailing whitespace for quirk fidelity.
func SanitizeSSEPayload(raw []byte) ([]byte, error) {
	text := scrubString(string(raw))
	text = dataURLBase64Pattern.ReplaceAllString(text, "data:image/png;base64,"+SyntheticPNGDataBase64)
	// Replace inline base64 blobs inside Gemini inlineData or Anthropic image
	// delta JSON lines without altering line delimiters or non-JSON [DONE] lines.
	text = replaceInlineJSONBase64InSSE(text)
	out := []byte(text)
	if len(out) > MaxCorpusFileBytes {
		return nil, fmt.Errorf("%w (%d bytes)", ErrCorpusFileTooLarge, len(out))
	}
	return out, nil
}

// DetectSecretViolations scans content and returns human-readable descriptions
// of any unredacted secret or credential pattern found.
func DetectSecretViolations(content []byte) []string {
	var findings []string
	for _, pat := range secretValuePatterns {
		if loc := pat.FindIndex(content); loc != nil {
			sample := string(content[loc[0]:min(loc[1], loc[0]+12)]) + "..."
			findings = append(findings, fmt.Sprintf("matched secret pattern %q (%s)", pat.String(), sample))
		}
	}
	if matches := credentialFieldPattern.FindAllSubmatch(content, -1); len(matches) > 0 {
		for _, m := range matches {
			val := string(m[2])
			if val != RedactedKeyPlaceholder {
				findings = append(findings, fmt.Sprintf("unredacted credential field %q", string(m[1])))
			}
		}
	}
	return findings
}

// ImportCorpusDir reads raw captures from incomingDir, sanitizes headers,
// secrets, PII, and base64 media, writes canonical files under destCorpusDir,
// and runs VerifyCorpusDir over destCorpusDir before returning. Any malformed
// capture, oversized payload, or residual secret violation aborts with an error.
func ImportCorpusDir(incomingDir, destCorpusDir string) (ImportReport, error) {
	info, err := os.Stat(incomingDir)
	if err != nil {
		return ImportReport{}, fmt.Errorf("stat incoming directory %s: %w", incomingDir, err)
	}
	if !info.IsDir() {
		return ImportReport{}, fmt.Errorf("incoming path %s is not a directory", incomingDir)
	}

	var written []string
	err = filepath.WalkDir(incomingDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if p != incomingDir && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		switch {
		case strings.HasSuffix(name, ".capture.json"):
			paths, err := importCaptureBundleFile(p, destCorpusDir)
			if err != nil {
				return fmt.Errorf("import %s: %w", p, err)
			}
			written = append(written, paths...)
		case strings.HasSuffix(name, ".request.json"):
			outPath, err := importStructuredFile(incomingDir, p, destCorpusDir, true)
			if err != nil {
				return fmt.Errorf("import %s: %w", p, err)
			}
			written = append(written, outPath)
		case strings.HasSuffix(name, ".stream.sse"):
			outPath, err := importStructuredFile(incomingDir, p, destCorpusDir, false)
			if err != nil {
				return fmt.Errorf("import %s: %w", p, err)
			}
			written = append(written, outPath)
		}
		return nil
	})
	if err != nil {
		return ImportReport{}, err
	}

	slices.Sort(written)
	written = slices.Compact(written)
	verifyRep, err := VerifyCorpusDir(destCorpusDir)
	if err != nil {
		return ImportReport{}, err
	}
	return ImportReport{
		ImportedFiles: written,
		TotalBytes:    verifyRep.TotalBytes,
	}, nil
}

// VerifyCorpusDir validates that corpusDir contains no .go files, no unredacted
// secrets, no disallowed header keys in meta.json, no single file above 512 KiB,
// and no more than 15 MiB in total. Missing corpusDir returns a zero report.
func VerifyCorpusDir(corpusDir string) (VerifyReport, error) {
	if _, err := os.Stat(corpusDir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return VerifyReport{}, nil
		}
		return VerifyReport{}, err
	}

	var report VerifyReport
	var violations []string
	recordingDirs := make(map[string]bool)

	err := filepath.WalkDir(corpusDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(corpusDir, p)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		if d.IsDir() {
			if p != corpusDir && (d.Name() == "_incoming" || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		if strings.HasSuffix(d.Name(), ".go") {
			violations = append(violations, fmt.Sprintf("%s: .go files are forbidden inside testdata", relSlash))
			return nil
		}

		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		report.CheckedFiles++
		report.TotalBytes += int64(len(data))
		if len(data) > MaxCorpusFileBytes {
			violations = append(violations, fmt.Sprintf("%s: size %d exceeds %d bytes", relSlash, len(data), MaxCorpusFileBytes))
		}
		for _, finding := range DetectSecretViolations(data) {
			violations = append(violations, fmt.Sprintf("%s: %s", relSlash, finding))
		}

		if strings.HasSuffix(d.Name(), ".request.json") || strings.HasSuffix(d.Name(), ".stream.sse") {
			recordingDirs[filepath.Dir(p)] = true
		}
		if d.Name() == "meta.json" {
			if err := verifyMetaBytes(data); err != nil {
				violations = append(violations, fmt.Sprintf("%s: %v", relSlash, err))
			}
		} else if strings.HasSuffix(d.Name(), ".json") {
			if _, err := parseJSONNode(data, true); err != nil {
				violations = append(violations, fmt.Sprintf("%s: invalid JSON: %v", relSlash, err))
			}
		}
		return nil
	})
	if err != nil {
		return report, err
	}

	for dir := range recordingDirs {
		metaPath := filepath.Join(dir, "meta.json")
		if _, err := os.Stat(metaPath); err != nil {
			relDir, _ := filepath.Rel(corpusDir, dir)
			violations = append(violations, fmt.Sprintf("%s: missing required meta.json", filepath.ToSlash(relDir)))
		}
	}
	if report.TotalBytes > MaxCorpusTotalBytes {
		violations = append(violations, fmt.Sprintf("total corpus size %d exceeds %d bytes (%v)", report.TotalBytes, MaxCorpusTotalBytes, ErrCorpusTotalTooLarge))
	}
	if len(violations) > 0 {
		slices.Sort(violations)
		return report, errors.New("corpus verification failed:\n  - " + strings.Join(violations, "\n  - "))
	}
	return report, nil
}

// verifyMetaBytes checks required fields and header allowlist compliance on meta.json.
func verifyMetaBytes(data []byte) error {
	meta, err := parseCorpusMeta(data)
	if err != nil {
		return err
	}
	if meta.Protocol == "" {
		return errors.New("meta.json missing protocol")
	}
	if meta.Client == "" && meta.Provider == "" {
		return errors.New("meta.json must specify client or provider")
	}
	for k := range meta.Headers {
		if !allowlistedMetaHeaders[strings.ToLower(k)] || k != strings.ToLower(k) {
			return fmt.Errorf("disallowed or non-lowercase header %q in meta.json", k)
		}
	}
	return nil
}

// importCaptureBundleFile imports one *.capture.json bundle into clients/ or upstreams/.
func importCaptureBundleFile(bundlePath, destCorpusDir string) ([]string, error) {
	raw, err := os.ReadFile(bundlePath)
	if err != nil {
		return nil, err
	}
	var capBundle IncomingCapture
	if err := json.Unmarshal(raw, &capBundle, jsontext.AllowInvalidUTF8(true)); err != nil {
		return nil, err
	}
	turn := max(capBundle.Turn, 1)
	meta := sanitizeMeta(capBundle.Meta, capBundle.RawHeaders)
	if meta.Protocol == "" {
		return nil, errors.New("capture meta.protocol is required")
	}
	scenario := cleanPathSegment(meta.Scenario, "default")

	var written []string
	if len(capBundle.RequestBody) > 0 {
		client := cleanPathSegment(meta.Client, "unknown-client")
		version := cleanPathSegment(meta.Version, "0.0.0")
		clientMeta := meta
		clientMeta.Client = client
		clientMeta.Version = version
		clientMeta.Scenario = scenario
		sanitizedReq, err := SanitizeJSONPayload(capBundle.RequestBody)
		if err != nil {
			return nil, err
		}
		dir := filepath.Join(destCorpusDir, "clients", client, version, scenario)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		reqFile := filepath.Join(dir, fmt.Sprintf("%d.request.json", turn))
		if err := os.WriteFile(reqFile, sanitizedReq, 0o644); err != nil {
			return nil, err
		}
		metaFile, err := writeCleanMeta(dir, clientMeta)
		if err != nil {
			return nil, err
		}
		written = append(written, filepath.ToSlash(reqFile), filepath.ToSlash(metaFile))
	}

	if capBundle.UpstreamSSE != "" {
		provider := cleanPathSegment(meta.Provider, "unknown-provider")
		model := cleanPathSegment(meta.Model, "unknown-model")
		upMeta := meta
		upMeta.Provider = provider
		upMeta.Model = model
		upMeta.Scenario = scenario
		upMeta.Stream = true
		sanitizedSSE, err := SanitizeSSEPayload([]byte(capBundle.UpstreamSSE))
		if err != nil {
			return nil, err
		}
		dir := filepath.Join(destCorpusDir, "upstreams", provider, model, scenario)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		sseFile := filepath.Join(dir, fmt.Sprintf("%d.stream.sse", turn))
		if err := os.WriteFile(sseFile, sanitizedSSE, 0o644); err != nil {
			return nil, err
		}
		metaFile, err := writeCleanMeta(dir, upMeta)
		if err != nil {
			return nil, err
		}
		written = append(written, filepath.ToSlash(sseFile), filepath.ToSlash(metaFile))
	}
	return written, nil
}

// importStructuredFile imports a pre-laid-out clients/.../*.request.json or
// upstreams/.../*.stream.sse file alongside its sibling meta.json.
func importStructuredFile(incomingRoot, srcFile, destCorpusDir string, isRequest bool) (string, error) {
	rel, err := filepath.Rel(incomingRoot, srcFile)
	if err != nil {
		return "", err
	}
	relSlash := filepath.ToSlash(rel)
	parts := strings.Split(relSlash, "/")
	expectedPrefix := "upstreams"
	if isRequest {
		expectedPrefix = "clients"
	}
	if len(parts) != 5 || parts[0] != expectedPrefix {
		return "", fmt.Errorf("structured file %s must match %s/<owner>/<ver_or_model>/<scenario>/<file>", relSlash, expectedPrefix)
	}

	metaSrc := filepath.Join(filepath.Dir(srcFile), "meta.json")
	metaRaw, err := os.ReadFile(metaSrc)
	if err != nil {
		return "", fmt.Errorf("read sibling meta.json: %w", err)
	}
	var rawMeta CorpusMeta
	if err := json.Unmarshal(metaRaw, &rawMeta); err != nil {
		return "", fmt.Errorf("parse sibling meta.json: %w", err)
	}
	cleanMeta := sanitizeMeta(rawMeta, nil)
	if isRequest {
		if cleanMeta.Client == "" {
			cleanMeta.Client = parts[1]
		}
		if cleanMeta.Version == "" {
			cleanMeta.Version = parts[2]
		}
	} else {
		if cleanMeta.Provider == "" {
			cleanMeta.Provider = parts[1]
		}
		if cleanMeta.Model == "" {
			cleanMeta.Model = parts[2]
		}
	}
	if cleanMeta.Scenario == "" {
		cleanMeta.Scenario = parts[3]
	}

	rawData, err := os.ReadFile(srcFile)
	if err != nil {
		return "", err
	}
	var sanitized []byte
	if isRequest {
		sanitized, err = SanitizeJSONPayload(rawData)
	} else {
		sanitized, err = SanitizeSSEPayload(rawData)
	}
	if err != nil {
		return "", err
	}

	destFile := filepath.Join(destCorpusDir, filepath.FromSlash(relSlash))
	if err := os.MkdirAll(filepath.Dir(destFile), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(destFile, sanitized, 0o644); err != nil {
		return "", err
	}
	if _, err := writeCleanMeta(filepath.Dir(destFile), cleanMeta); err != nil {
		return "", err
	}
	return filepath.ToSlash(destFile), nil
}

// sanitizeMeta canonicalizes protocol IDs, scrubs notes, and filters headers.
func sanitizeMeta(meta CorpusMeta, extraHeaders map[string]string) CorpusMeta {
	if canonical, ok := ParseProtocolDirName(string(meta.Protocol)); ok {
		meta.Protocol = canonical
	}
	merged := make(map[string]string, len(meta.Headers)+len(extraHeaders))
	maps.Copy(merged, extraHeaders)
	maps.Copy(merged, meta.Headers)
	meta.Headers = FilterMetaHeaders(merged)
	meta.Notes = scrubString(meta.Notes)
	return meta
}

// writeCleanMeta formats and writes meta.json inside dir.
func writeCleanMeta(dir string, meta CorpusMeta) (string, error) {
	encoded, err := MarshalDeterministicIndent(meta)
	if err != nil {
		return "", err
	}
	target := filepath.Join(dir, "meta.json")
	if err := os.WriteFile(target, encoded, 0o644); err != nil {
		return "", err
	}
	return target, nil
}

// cleanPathSegment restricts directory components to safe path characters.
func cleanPathSegment(value, fallback string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return fallback
	}
	var b strings.Builder
	for i := range len(trimmed) {
		c := trimmed[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			_ = b.WriteByte(c)
		} else {
			_ = b.WriteByte('_')
		}
	}
	res := strings.Trim(b.String(), ".")
	if res == "" {
		return fallback
	}
	return res
}

// sanitizeJSONNode recursively scrubs string fields and replaces inline base64
// media objects inside n.
func sanitizeJSONNode(n *jsonNode, parentKey string) {
	switch n.kind {
	case nodeString:
		lowerKey := strings.ToLower(parentKey)
		if lowerKey == "api_key" || lowerKey == "x-api-key" || lowerKey == "authorization" || lowerKey == "access_token" || lowerKey == "refresh_token" || lowerKey == "client_secret" {
			n.strVal = RedactedKeyPlaceholder
			return
		}
		s := dataURLBase64Pattern.ReplaceAllString(n.strVal, "data:image/png;base64,"+SyntheticPNGDataBase64)
		n.strVal = scrubString(s)
	case nodeArray:
		for i := range n.arrVal {
			sanitizeJSONNode(&n.arrVal[i], parentKey)
		}
	case nodeObject:
		replaceObjectBase64Media(n.objVal)
		for k, v := range n.objVal {
			sanitizeJSONNode(&v, k)
			n.objVal[k] = v
		}
	}
}

// replaceObjectBase64Media detects Anthropic source{type:"base64",data:...},
// Gemini inlineData{mimeType:...,data:...}, and OpenAI input_audio/file base64
// containers and replaces their payload with SyntheticPNGDataBase64.
func replaceObjectBase64Media(obj map[string]jsonNode) {
	// Anthropic Messages base64 image/document source block.
	if typ, ok := obj["type"]; ok && typ.kind == nodeString && typ.strVal == "base64" {
		if dataNode, hasData := obj["data"]; hasData && dataNode.kind == nodeString && dataNode.strVal != "" {
			obj["data"] = jsonNode{kind: nodeString, strVal: SyntheticPNGDataBase64}
			if _, hasMT := obj["media_type"]; hasMT {
				obj["media_type"] = jsonNode{kind: nodeString, strVal: "image/png"}
			}
			return
		}
	}
	// Gemini inlineData{mimeType, data} object.
	if _, hasMime := obj["mimeType"]; hasMime {
		if dataNode, hasData := obj["data"]; hasData && dataNode.kind == nodeString && dataNode.strVal != "" {
			obj["data"] = jsonNode{kind: nodeString, strVal: SyntheticPNGDataBase64}
			obj["mimeType"] = jsonNode{kind: nodeString, strVal: "image/png"}
			return
		}
	}
	// Chat input_audio{data, format} object.
	if _, hasFmt := obj["format"]; hasFmt {
		if dataNode, hasData := obj["data"]; hasData && dataNode.kind == nodeString && len(dataNode.strVal) > 64 {
			obj["data"] = jsonNode{kind: nodeString, strVal: SyntheticPNGDataBase64}
		}
	}
	// Chat/Responses file_data field when not already a data: URL.
	if fd, hasFD := obj["file_data"]; hasFD && fd.kind == nodeString && !strings.HasPrefix(fd.strVal, "data:") && len(fd.strVal) > 64 {
		obj["file_data"] = jsonNode{kind: nodeString, strVal: SyntheticPNGDataBase64}
	}
}

// replaceInlineJSONBase64InSSE replaces long base64 data fields in Gemini and
// Anthropic JSON SSE data lines without reformatting line breaks.
func replaceInlineJSONBase64InSSE(text string) string {
	inlinePattern := regexp.MustCompile(`("(?:inlineData|source)"\s*:\s*\{[^{}]*?"data"\s*:\s*")([A-Za-z0-9+/=]{96,})(")`)
	return inlinePattern.ReplaceAllString(text, "${1}"+SyntheticPNGDataBase64+"${3}")
}

// scrubString applies secret, email, and user-home regex replacements to s.
func scrubString(s string) string {
	out := credentialFieldPattern.ReplaceAllString(s, "${1}"+RedactedKeyPlaceholder+"${3}")
	for _, pat := range secretValuePatterns {
		out = pat.ReplaceAllString(out, RedactedKeyPlaceholder)
	}
	out = emailPattern.ReplaceAllString(out, RedactedEmailPlaceholder)
	out = unixHomePattern.ReplaceAllString(out, RedactedHomePlaceholder)
	out = winSlashHomePattern.ReplaceAllString(out, RedactedHomePlaceholder)
	out = winEscapedHomePattern.ReplaceAllString(out, RedactedHomePlaceholder)
	out = winBackslashHomePattern.ReplaceAllString(out, RedactedHomePlaceholder)
	return out
}

// writeSanitizedNode encodes n preserving original numeric token spellings where
// available while sorting object keys deterministically.
func writeSanitizedNode(enc *jsontext.Encoder, n jsonNode) error {
	switch n.kind {
	case nodeNumber:
		if n.numVal.raw != "" {
			return enc.WriteValue(jsontext.Value(n.numVal.raw))
		}
		return enc.WriteValue(jsontext.Value(n.numVal.canonicalString()))
	case nodeArray:
		if err := enc.WriteToken(jsontext.BeginArray); err != nil {
			return err
		}
		for _, elem := range n.arrVal {
			if err := writeSanitizedNode(enc, elem); err != nil {
				return err
			}
		}
		return enc.WriteToken(jsontext.EndArray)
	case nodeObject:
		if err := enc.WriteToken(jsontext.BeginObject); err != nil {
			return err
		}
		keys := make([]string, 0, len(n.objVal))
		for k := range n.objVal {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			if err := enc.WriteToken(jsontext.String(k)); err != nil {
				return err
			}
			if err := writeSanitizedNode(enc, n.objVal[k]); err != nil {
				return err
			}
		}
		return enc.WriteToken(jsontext.EndObject)
	default:
		return writeCanonicalNode(enc, n)
	}
}
