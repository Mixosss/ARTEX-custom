package server

import (
	"context"
	"iter"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/norma/llm"
)

type livenessPlannerProvider struct {
	calls     atomic.Int32
	emptyOnly bool
}

func (*livenessPlannerProvider) Complete(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return llm.Message{}, "", llm.Usage{}, context.Canceled
}

func (p *livenessPlannerProvider) Stream(_ context.Context, _ llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		call := p.calls.Add(1)
		if p.emptyOnly {
			call = 1
		}
		var events []llm.StreamEvent
		switch call {
		case 1:
			events = []llm.StreamEvent{
				{Type: llm.SETextDelta, Text: "no new direction in this fixture round"},
				{Type: llm.SEMessageDelta, StopReason: "end_turn"},
			}
		case 2:
			events = []llm.StreamEvent{
				{Type: llm.SEToolUseStart, ToolID: "liveness-add-intent", ToolName: "add_intent"},
				{Type: llm.SEToolInputJSON, Text: `{"summary":"verify one scoped planner direction"}`},
				{Type: llm.SEMessageDelta, StopReason: "tool_use"},
			}
		default:
			events = []llm.StreamEvent{
				{Type: llm.SETextDelta, Text: "scoped direction submitted"},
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

type livenessBlockingWorkerProvider struct {
	calls atomic.Int32
}

func (*livenessBlockingWorkerProvider) Complete(ctx context.Context, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	<-ctx.Done()
	return llm.Message{}, "", llm.Usage{}, ctx.Err()
}

func (p *livenessBlockingWorkerProvider) Stream(ctx context.Context, _ llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		p.calls.Add(1)
		<-ctx.Done()
		yield(llm.StreamEvent{}, ctx.Err())
	}
}

func TestPlannerNoProgressRetryDelayBackoff(t *testing.T) {
	if got := plannerNoProgressRetryDelay(0); got != 0 {
		t.Fatalf("productive round retry delay=%s, want 0", got)
	}
	for round, want := range []time.Duration{2, 4, 8, 16, 30, 30, 30} {
		if got := plannerNoProgressRetryDelay(round + 1); got != want*time.Second {
			t.Fatalf("retry round %d delay=%s want %s", round+1, got, want*time.Second)
		}
	}
}

func TestPlannerEngineRetriesAnEmptyRoundUntilAnIntentAppears(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	defer m.Close()
	task, err := m.CreateTask("planner liveness retry", "complete the goal", nil, 0, 60)
	if err != nil {
		t.Fatal(err)
	}
	defer m.DeleteTask(task.ID, DeleteTaskOptions{})
	goalID, err := task.Store.AddGoal(map[string]any{"text": "complete the goal"}, "test")
	if err != nil {
		t.Fatal(err)
	}
	plannerProvider := &livenessPlannerProvider{}
	planner := agent.NewPlanner(plannerProvider, "fixture", t.TempDir(), nil, 0, 0)
	planner.SetNonStreaming(func() bool { return false })
	planner.SetCompactor(nil)
	workerProvider := &livenessBlockingWorkerProvider{}
	worker := agent.NewWorker(workerProvider, "fixture", t.TempDir(), nil, 0, 0)
	worker.SetNonStreaming(func() bool { return false })
	e := NewEngine(m)
	defer e.StopTask(task.ID)
	e.SetAuthoritativeAgentResolver(func(*Task) (*agent.Planner, *agent.Worker) { return planner, worker })
	e.SetReadiness(func() bool { return true })
	if err := m.SetTaskStatus(task.ID, "running"); err != nil {
		t.Fatal(err)
	}
	// The long heartbeat remains a backstop. Empty successful planner rounds
	// must retry independently until an intent exists, then stop retrying.
	task.PlanHeartbeatSeconds = 3600
	e.debounce = 5 * time.Millisecond
	e.Run(t.Context(), task)

	deadline := time.After(12 * time.Second)
	for {
		active, activeErr := task.Store.HasActiveIntent()
		if activeErr != nil {
			t.Fatal(activeErr)
		}
		if active {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("planner did not create an intent before the long heartbeat; calls=%d", plannerProvider.calls.Load())
		case <-time.After(20 * time.Millisecond):
		}
	}
	if _, err := task.Store.GetNode(goalID); err != nil {
		t.Fatalf("goal disappeared: %v", err)
	}
	callsAtProgress := plannerProvider.calls.Load()
	if callsAtProgress < 3 {
		t.Fatalf("planner calls=%d, want empty round, add_intent round, and final round", callsAtProgress)
	}
	select {
	case <-deadline:
	case <-time.After(20 * time.Millisecond):
	}
	// Ensure the fixture really reached the worker and stayed in flight.
	waitWorkerCondition(t, func() bool { return workerProvider.calls.Load() > 0 })
	time.Sleep(3 * time.Second)
	if got := plannerProvider.calls.Load(); got != callsAtProgress {
		t.Fatalf("planner retried despite an active intent: calls=%d then %d", callsAtProgress, got)
	}
}

type cancelAfterGoalProvider struct {
	calls         atomic.Int32
	reachedSecond chan struct{}
	secondOnce    sync.Once
}

func (*cancelAfterGoalProvider) Complete(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return llm.Message{}, "", llm.Usage{}, context.Canceled
}

func (p *cancelAfterGoalProvider) Stream(ctx context.Context, _ llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		if p.calls.Add(1) == 1 {
			for _, event := range []llm.StreamEvent{
				{Type: llm.SEToolUseStart, ToolID: "cancel-goal-met", ToolName: "goal_met"},
				{Type: llm.SEToolInputJSON, Text: `{"reason":"fixture completion before pause"}`},
				{Type: llm.SEMessageDelta, StopReason: "tool_use"},
			} {
				if !yield(event, nil) {
					return
				}
			}
			return
		}
		p.secondOnce.Do(func() { close(p.reachedSecond) })
		<-ctx.Done()
		yield(llm.StreamEvent{}, ctx.Err())
	}
}

func TestCancelledPlannerDoesNotCommitLateGoalMet(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	defer m.Close()
	task, err := m.CreateTask("cancelled planner commit", "complete only if still active", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer m.DeleteTask(task.ID, DeleteTaskOptions{})
	if _, err := task.Store.AddGoal(map[string]any{"text": "fixture open goal"}, "test"); err != nil {
		t.Fatal(err)
	}
	plannerProvider := &cancelAfterGoalProvider{reachedSecond: make(chan struct{})}
	planner := agent.NewPlanner(plannerProvider, "fixture", t.TempDir(), nil, 0, 0)
	planner.SetNonStreaming(func() bool { return false })
	planner.SetCompactor(nil)
	workerProvider := &livenessBlockingWorkerProvider{}
	worker := agent.NewWorker(workerProvider, "fixture", t.TempDir(), nil, 0, 0)
	worker.SetNonStreaming(func() bool { return false })
	e := NewEngine(m)
	defer e.StopTask(task.ID)
	e.SetAuthoritativeAgentResolver(func(*Task) (*agent.Planner, *agent.Worker) { return planner, worker })
	e.SetReadiness(func() bool { return true })
	if err := m.SetTaskStatus(task.ID, "running"); err != nil {
		t.Fatal(err)
	}
	e.debounce = 5 * time.Millisecond
	e.Run(t.Context(), task)

	select {
	case <-plannerProvider.reachedSecond:
	case <-time.After(8 * time.Second):
		t.Fatal("planner did not reach the post-goal_met model turn")
	}
	if err := m.SetTaskPaused(task.ID, true); err != nil {
		t.Fatal(err)
	}
	e.Pause(task.ID, context.Canceled)
	time.Sleep(500 * time.Millisecond)

	if got := m.TaskStatus(task.ID); got != "running" {
		t.Fatalf("status=%q, want running because the planning round was cancelled", got)
	}
	var status string
	var paused bool
	taskID, err := strconv.ParseInt(task.ID, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.pg.QueryRow(`SELECT status, paused FROM tasks WHERE id=$1`, taskID).Scan(&status, &paused); err != nil {
		t.Fatal(err)
	}
	if status != "running" || !paused {
		t.Fatalf("persisted status=%q paused=%v, want running with pause preserved", status, paused)
	}
}
