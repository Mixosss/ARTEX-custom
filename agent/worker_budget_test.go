package agent

import (
	"strings"
	"testing"
	"time"
)

// A worker that does not know its wall-clock budget spends the last turns of a run
// on a long tool, gets cut, and writes nothing back: the intent ends exhausted with
// no usable result. Half the intents of a live task ended that way.
func TestWorkerBudgetBlockStatesTheBudget(t *testing.T) {
	got := workerBudgetBlock(10 * time.Minute)
	if !strings.Contains(got, "600 seconds") {
		t.Fatalf("budget not stated in seconds: %q", got)
	}
	if !strings.Contains(got, "Write a fact") {
		t.Fatalf("budget block does not tell the worker to write back before the cut: %q", got)
	}
	if !strings.Contains(got, "budget") {
		t.Fatalf("budget block says nothing about the budget: %q", got)
	}
}

// No budget configured (0 = unlimited) must leave the prompt exactly as it was.
func TestWorkerBudgetBlockIsEmptyWithoutABudget(t *testing.T) {
	if got := workerBudgetBlock(0); got != "" {
		t.Fatalf("zero budget produced a block: %q", got)
	}
	if got := workerBudgetBlock(-1 * time.Minute); got != "" {
		t.Fatalf("negative budget produced a block: %q", got)
	}
}

func TestWorkerBudgetBlockRequiresIncrementalWriteback(t *testing.T) {
	got := workerBudgetBlock(30 * time.Minute)
	for _, want := range []string{"insert_assets", "record_fact", "report_finding", "Before starting another long tool"} {
		if !strings.Contains(got, want) {
			t.Fatalf("wall-clock budget block lacks %q: %q", want, got)
		}
	}
}

func TestWorkerStepBudgetBlockMatchesConfiguredLimit(t *testing.T) {
	if got := workerStepBudgetBlock(0); got != "" {
		t.Fatalf("unlimited worker budget produced a block: %q", got)
	}
	got := workerStepBudgetBlock(40)
	for _, want := range []string{"40 tool-use rounds", "insert_assets", "record_fact", "wrap-up"} {
		if !strings.Contains(got, want) {
			t.Fatalf("step budget block lacks %q: %q", want, got)
		}
	}
}

func TestWorkerSettlementRequiresCheckpointBeforeSummary(t *testing.T) {
	for _, want := range []string{"不要先输出结束总结", "至少完成必要的写回工具调用", "insert_assets", "record_fact", "report_finding"} {
		if !strings.Contains(settleWrapUpPrompt, want) {
			t.Fatalf("worker settlement prompt lacks %q: %q", want, settleWrapUpPrompt)
		}
	}
}