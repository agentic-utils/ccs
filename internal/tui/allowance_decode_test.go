package tui

import (
	"strings"
	"testing"
)

func TestDecodeAllowanceSkipsMissingPercentages(t *testing.T) {
	got, err := decodeAllowance(strings.NewReader(`{"limits":[{"kind":"session","percent":null},{"kind":"weekly_all","percent":0},{"kind":"other"}]}`))
	if err != nil || len(got) != 1 || got[0].Kind != "weekly_all" || got[0].Percent != 0 {
		t.Fatalf("allowance %+v, %v", got, err)
	}
}
