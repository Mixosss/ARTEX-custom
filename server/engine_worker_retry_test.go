package server

import (
	"testing"

	"github.com/Autumn-27/artex/agent"
)

func TestWriteCountsAccumulateAcrossModelRetries(t *testing.T) {
	first := agent.WriteCounts{Facts: 1, Assets: 2, Findings: 1}
	second := agent.WriteCounts{Facts: 2, Intelligence: 3}
	got := addWriteCounts(first, second)
	want := agent.WriteCounts{Facts: 3, Assets: 2, Findings: 1, Intelligence: 3}
	if got != want {
		t.Fatalf("addWriteCounts=%+v want %+v", got, want)
	}
}
