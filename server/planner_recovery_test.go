package server

import (
	"context"
	"testing"
	"time"

	"github.com/Autumn-27/artex/agent"
)

func TestPlannerRecoverySkipsNewlyAddedIntent(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	defer m.Close()
	task, err := m.CreateTask("recovery frontier recheck", "fixture goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer m.DeleteTask(task.ID, DeleteTaskOptions{})
	if _, err := task.Store.AddGoal(map[string]any{"text": "fixture goal"}, "test"); err != nil {
		t.Fatal(err)
	}
	provider := &livenessPlannerProvider{emptyOnly: true}
	planner := agent.NewPlanner(provider, "fixture", t.TempDir(), nil, 0, 0)
	planner.SetCompactor(nil)
	e := NewEngine(m)
	e.debounce = time.Millisecond
	e.SetAuthoritativeAgentResolver(func(*Task) (*agent.Planner, *agent.Worker) { return planner, nil })
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); e.plannerLoop(ctx, task) }()
	defer func() { cancel(); <-done }()
	task.Notify()
	waitWorkerCondition(t, func() bool { return provider.calls.Load() == 1 && e.inflightCount(task.ID) == 0 })
	// Deliberately bypass Notify to exercise only the already-armed retry timer.
	if _, err := task.Store.AddIntent(map[string]any{"summary": "externally supplied work"}, 5, nil, "human"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(plannerNoProgressRetryBase + 500*time.Millisecond)
	if got := provider.calls.Load(); got != 1 {
		t.Fatalf("planner calls=%d, want one call because active work appeared before retry", got)
	}
}

func TestPlannerRecoveryHasFiniteAttemptLimit(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	defer m.Close()
	task, err := m.CreateTask("finite planner recovery", "fixture goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer m.DeleteTask(task.ID, DeleteTaskOptions{})
	if _, err := task.Store.AddGoal(map[string]any{"text": "fixture goal"}, "test"); err != nil {
		t.Fatal(err)
	}
	provider := &livenessPlannerProvider{emptyOnly: true}
	planner := agent.NewPlanner(provider, "fixture", t.TempDir(), nil, 0, 0)
	planner.SetCompactor(nil)
	e := NewEngine(m)
	e.debounce = time.Millisecond
	e.SetAuthoritativeAgentResolver(func(*Task) (*agent.Planner, *agent.Worker) { return planner, nil })
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); e.plannerLoop(ctx, task) }()
	defer func() { cancel(); <-done }()
	task.Notify()
	deadline := time.NewTimer(22 * time.Second)
	defer deadline.Stop()
	for provider.calls.Load() < 1+plannerNoProgressRetryLimit || e.inflightCount(task.ID) > 0 {
		select {
		case <-deadline.C:
			t.Fatalf("planner calls=%d, want initial plus %d recovery attempts", provider.calls.Load(), plannerNoProgressRetryLimit)
		case <-time.After(20 * time.Millisecond):
		}
	}
	time.Sleep(500 * time.Millisecond)
	if got := provider.calls.Load(); got != 1+plannerNoProgressRetryLimit {
		t.Fatalf("planner calls=%d, exceeded bounded recovery limit", got)
	}
}
