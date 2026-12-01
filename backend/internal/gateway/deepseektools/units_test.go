package deepseektools

import "testing"

// TestBillableUnitsReadsReportedPageCount covers the page-billed OCR tool. A
// numeric count is charged as reported, an explicit zero and an absent field
// report no billable quantity, numeric strings are accepted because relays
// sometimes re-encode counts, and fractional pages truncate.
func TestBillableUnitsReadsReportedPageCount(t *testing.T) {
	spec, ok := SpecFor(ToolOCR)
	if !ok {
		t.Fatal("ocr is not served")
	}
	cases := []struct {
		name string
		body string
		want int
	}{
		{"numeric", `{"page_count":3}`, 3},
		{"numeric string", `{"page_count":"7"}`, 7},
		{"zero", `{"page_count":0}`, 0},
		{"fraction truncates", `{"page_count":2.9}`, 2},
		{"absent", `{"pages":[]}`, 0},
		{"malformed", `not json`, 0},
		{"negative", `{"page_count":-4}`, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := BillableUnits(spec, []byte(tc.body)); got != tc.want {
				t.Fatalf("BillableUnits(%s) = %d, want %d", tc.body, got, tc.want)
			}
		})
	}
}

// TestBillableUnitsChargesOneCallForJSONTools covers the call-billed tools.
// Search and Fetch charge one unit per successful response regardless of body
// shape, and never read a page count.
func TestBillableUnitsChargesOneCallForJSONTools(t *testing.T) {
	for _, tool := range []Tool{ToolSearch, ToolFetch} {
		spec, ok := SpecFor(tool)
		if !ok {
			t.Fatalf("%s is not served", tool)
		}
		if spec.BillsPages() {
			t.Fatalf("%s must not bill pages", tool)
		}
		if got := BillableUnits(spec, []byte(`{"results":[]}`)); got != 1 {
			t.Fatalf("%s charged %d calls, want 1", tool, got)
		}
	}
}

// TestBilledHoursConvertsReportedDuration covers the duration-billed ASR tool.
// DeepSeek reports milliseconds while the operator prices per hour, so a
// reported length converts before pricing and an unusable length reports zero.
func TestBilledHoursConvertsReportedDuration(t *testing.T) {
	spec, ok := SpecFor(ToolASR)
	if !ok {
		t.Fatal("asr is not served")
	}
	if !spec.BillsHours() {
		t.Fatal("asr must bill hours")
	}
	cases := []struct {
		name string
		body string
		want float64
	}{
		{"one hour", `{"duration_ms":3600000}`, 1},
		{"measured sample", `{"duration_ms":2760}`, 2760.0 / 3600000.0},
		{"numeric string", `{"duration_ms":"1800000"}`, 0.5},
		{"absent", `{"text":"hi"}`, 0},
		{"zero", `{"duration_ms":0}`, 0},
		{"negative", `{"duration_ms":-5}`, 0},
		{"malformed", `not json`, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := BilledHours(spec, []byte(tc.body))
			if diff := got - tc.want; diff > 1e-12 || diff < -1e-12 {
				t.Fatalf("BilledHours(%s) = %v, want %v", tc.body, got, tc.want)
			}
		})
	}
}

// TestBilledHoursIgnoresOtherTools keeps the duration conversion on ASR alone,
// so a page-billed or call-billed response cannot be charged as audio length.
func TestBilledHoursIgnoresOtherTools(t *testing.T) {
	for _, tool := range []Tool{ToolOCR, ToolSearch, ToolFetch, ToolTTS} {
		spec, ok := SpecFor(tool)
		if !ok {
			t.Fatalf("%s is not served", tool)
		}
		if got := BilledHours(spec, []byte(`{"duration_ms":3600000}`)); got != 0 {
			t.Fatalf("%s billed %v hours", tool, got)
		}
	}
}

// TestSpecForRejectsUnknownTool keeps an unserved suffix from reaching a
// provider. Surrounding whitespace resolves, because route suffixes arrive
// already trimmed but a caller may pass configuration text verbatim.
func TestSpecForRejectsUnknownTool(t *testing.T) {
	if _, ok := SpecFor(Tool("speech")); ok {
		t.Fatal("an unknown tool resolved to a specification")
	}
	if _, ok := SpecFor(Tool(" ocr ")); !ok {
		t.Fatal("a trimmed tool suffix did not resolve")
	}
}
