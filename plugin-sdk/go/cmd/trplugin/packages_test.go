package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/TokenFlux/TokenRouter/plugin-sdk/go/pkgfmt"
)

// TestPackAndValidateRejectsChangedArchive exercises the public CLI dispatch
// with a static plugin and its release checksum file. A changed archive must
// fail validation even before the extractor interprets the damaged contents.
func TestPackAndValidateRejectsChangedArchive(t *testing.T) {
	t.Setenv("GITHUB_REF_NAME", "")
	directory := t.TempDir()
	frontend := filepath.Join(directory, "frontend")
	if err := os.Mkdir(frontend, 0o755); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"schemaVersion":1,"id":"test.plugin","version":"1.0.0","apiVersion":1,"minHostVersion":"0.5.0","name":{"en":"Test"},"description":{"en":"Fixture plugin"},"frontend":{"entry":"frontend/index.js","pages":[]}}`)
	manifestPath := filepath.Join(directory, "plugin.json")
	if err := os.WriteFile(manifestPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(frontend, "index.js"), []byte("console.log('fixture')"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(directory, "release")
	var output bytes.Buffer
	if err := run([]string{"pack", "--manifest", manifestPath, "--frontend", frontend, "--out", out}, &output); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(out, "test.plugin-1.0.0-any.tar.gz")
	if err := run([]string{"validate", archive}, &output); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 1
	if err := os.WriteFile(archive, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"validate", archive}, &output); err == nil {
		t.Fatal("changed archive accepted")
	}
}

// TestStandaloneArchive proves independent sites can carry nested chunks and
// larger media without including adjacent unpublished directories.
func TestStandaloneArchive(t *testing.T) {
	t.Setenv("GITHUB_REF_NAME", "")
	dir := t.TempDir()
	src := filepath.Join(dir, "frontend")
	out := filepath.Join(dir, "output")
	files := map[string][]byte{
		"plugin.json":                     []byte(`{"schemaVersion":1,"id":"test.website","version":"1.0.0","apiVersion":1,"minHostVersion":"0.5.0","name":{"en":"Site"},"description":{"en":"Fixture"},"frontend":{"pages":[{"id":"start","audience":"public","mount":"/launch","document":"frontend/site/index.html","title":{"en":"Start"}}]}}`),
		"frontend/site/index.html":        []byte("<!doctype html><html><head><title>Example</title></head></html>"),
		"frontend/site/assets/demo.js":    []byte("export default 1"),
		"frontend/site/assets/sound.mp3":  make([]byte, 9<<20),
		"frontend/unrelated/private.json": []byte("excluded"),
	}
	for rel, body := range files {
		dest := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dest, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var log bytes.Buffer
	if err := run([]string{"pack", "--manifest", filepath.Join(dir, "plugin.json"), "--frontend", src, "--out", out}, &log); err != nil {
		t.Fatal(err)
	}
	archive, err := os.Open(filepath.Join(out, "test.website-1.0.0-any.tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = archive.Close() }()
	pkg, err := pkgfmt.Extract(archive, filepath.Join(dir, "unpacked"), pkgfmt.Options{Platform: "any"})
	if err != nil {
		t.Fatal(err)
	}
	if pkg.Files["frontend/site/assets/sound.mp3"].Size != 9<<20 || pkg.Files["frontend/site/assets/demo.js"].Size == 0 || pkg.Files["frontend/unrelated/private.json"].Size != 0 {
		t.Fatalf("unexpected frontend tree: %v", pkg.Files)
	}
}
