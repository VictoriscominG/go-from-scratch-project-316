package main

import (
	"bytes"
	"testing"
)

// CLI печатает отчёт как есть и добавляет ровно один перевод строки.
func TestPrintReportWritesJSONAsIs(t *testing.T) {
	report := []byte("{\n  \"a\": 1\n}")
	var buf bytes.Buffer

	printReport(&buf, report)

	if got, want := buf.String(), string(report)+"\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}
