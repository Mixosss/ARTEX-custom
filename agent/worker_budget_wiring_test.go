package agent

import (
	"context"
	"encoding/json"
	"iter"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	actool "github.com/Autumn-27/norma/tool"
)

// workerBudgetProvider performs one probe tool turn so a configured MaxTurns=1
// must transition into settlement on the second request.
type workerBudgetProvider struct {
	mu       sync.Mutex
	requests []llm.CompletionRequest
	intentID int64
}

func (p *workerBudgetProvider) Stream(_ context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	p.mu.Lock()
	p.requests = append(p.requests, req)
	call := len(p.requests)
	p.mu.Unlock()

	return func(yield func(llm.StreamEvent, error) bool) {
		var events []llm.StreamEvent
		if call == 1 {
			events = []llm.StreamEvent{
				{Type: llm.SEToolUseStart, ToolID: "budget-probe-1", ToolName: "BudgetWiringProbe"},
				{Type: llm.SEToolInputJSON, Text: `{}`},
				{Type: llm.SEMessageDelta, StopReason: "tool_use"},
			}
		} else if call == 2 {
			// The main turn has exhausted its budget. Write the confirmed result
			// through the actual domain tool during settlement before replying.
			input, _ := json.Marshal(map[string]any{
				"intent_id":  p.intentID,
				"summary":    "fixture observation saved during settlement",
				"evidence":   "BudgetWiringProbe returned fixture step complete",
				"confidence": "observed",
			})
			events = []llm.StreamEvent{
				{Type: llm.SEToolUseStart, ToolID: "budget-checkpoint-1", ToolName: "record_fact"},
				{Type: llm.SEToolInputJSON, Text: string(input)},
				{Type: llm.SEMessageDelta, StopReason: "tool_use"},
			}
		} else {
			events = []llm.StreamEvent{
				{Type: llm.SETextDelta, Text: "checkpoint complete"},
				{Type: llm.SEMessageDelta, StopReason: "end_turn"},
			}
		}
		for _, event := range events {
			if !yield(event, nil) {
				return
			}
		}
	}
}

func (p *workerBudgetProvider) Complete(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return llm.Message{}, "", llm.Usage{}, context.Canceled
}

func TestWorkerMaxTurnsReachesSDKAndEntersSettlement(t *testing.T) {
	testWorkerBudgetCheckpoint(t, false)
}

func TestWorkerTimeoutKeepsSettlementWritebackAlive(t *testing.T) {
	testWorkerBudgetCheckpoint(t, true)
}

func testWorkerBudgetCheckpoint(t *testing.T, timeout bool) {
	t.Helper()
	d := testDB(t)
	defer d.Close()

	task, err := d.CreateTask("worker budget wiring", "verify configured step limit", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)

	store := d.Exploration(task.ExplorationID)
	payload := map[string]any{"summary": "run one scoped probe and checkpoint the result"}
	intentID, err := store.AddIntent(payload, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}

	var probeCalls int
	probe := actool.Build(actool.Spec{
		Name:   "BudgetWiringProbe",
		Schema: map[string]any{"type": "object"},
		Run: func(ctx context.Context, _ json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			probeCalls++
			if timeout {
				<-ctx.Done() // emulate a long tool interrupted by MaxDuration
				return actool.Text("fixture step complete before tool timeout"), ctx.Err()
			}
			return actool.Text("fixture step complete"), nil
		},
	})
	provider := &workerBudgetProvider{intentID: intentID}
	turns := 1
	runDuration := 10 * time.Minute
	wantReason := harness.ReasonMaxTurns
	if timeout {
		turns = 0
		runDuration = 250 * time.Millisecond
		wantReason = harness.ReasonTimeout
	}
	worker := NewWorker(provider, "fixture-model", t.TempDir(), nil, 0, turns, probe)
	worker.SetRunTimeout(runDuration)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	reason, wrote, err := worker.Execute(ctx, "budget-fixture", task.ID, nil, store,
		&db.Node{ID: intentID, Payload: rawPayload}, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("Execute error: %v", err)
	}
	if reason != wantReason {
		t.Fatalf("terminal reason=%q, want %q; configured worker budget was not enforced", reason, wantReason)
	}
	if probeCalls != 1 {
		t.Fatalf("probe calls=%d, want exactly one working tool turn", probeCalls)
	}
	if len(provider.requests) != 3 {
		t.Fatalf("model requests=%d, want work, settlement checkpoint, and final summary", len(provider.requests))
	}
	if wrote.Facts != 1 {
		t.Fatalf("settlement writes=%+v, want one persisted fact after budget exhaustion", wrote)
	}
	facts, err := store.ListByKind(db.KindFact, 100)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, fact := range facts {
		if strings.Contains(string(fact.Payload), "fixture observation saved during settlement") {
			found = true
		}
	}
	if !found {
		t.Fatal("budget exhaustion lost the settlement checkpoint from PostgreSQL")
	}
	firstSystem := strings.Join(provider.requests[0].System, "\n")
	if !timeout {
		for _, want := range []string{"RUN STEP BUDGET", "1 tool-use rounds", "checkpoint confirmed results"} {
			if !strings.Contains(firstSystem, want) {
				t.Fatalf("first request system prompt lacks %q: %s", want, firstSystem)
			}
		}
	}
	for _, tool := range provider.requests[1].Tools {
		if tool.Name == "Bash" {
			t.Fatal("settlement must hide Bash while preserving record_fact")
		}
	}
}
