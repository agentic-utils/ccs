package transcript

import (
	"reflect"
	"strings"
	"testing"
)

func scratchRecords() string {
	return strings.Repeat(`{"type":"assistant","message":{"content":[{"type":"text","text":"`+strings.Repeat("example output ", 1024)+`"}]}}
{"type":"user","message":{"content":"continue"}}
{"type":"assistant","message":{}}
invalid
`, 128)
}

func TestScanScratch(t *testing.T) {
	data := scratchRecords()
	var lines [][]byte
	for _, line := range strings.SplitAfter(data, "\n") {
		if line != "" {
			lines = append(lines, []byte(line))
		}
	}
	separate := testing.AllocsPerRun(3, func() {
		var c Conversation
		for _, line := range lines {
			ParseLine(&c, line)
		}
	})
	scanned := testing.AllocsPerRun(3, func() {
		consumeLines(new(Conversation), strings.NewReader(data))
	})
	// Allow reader overhead but save at least one allocation per four records.
	if scanned+float64(len(lines)/4) > separate {
		t.Errorf("scan allocated %.0f times, independent records %.0f", scanned, separate)
	}
	var want, got Conversation
	for _, line := range lines {
		ParseLine(&want, line)
	}
	if _, _, _, err := consumeLines(&got, strings.NewReader(data)); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("scan differs from independent records: %v", err)
	}
}

func BenchmarkScanScratch(b *testing.B) {
	data := scratchRecords()
	b.ReportAllocs()
	for b.Loop() {
		_, _, _, err := consumeLines(new(Conversation), strings.NewReader(data))
		if err != nil {
			b.Fatal(err)
		}
	}
}
