package agent

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
)

func TestPlannerAddIntentBatchFailureIsToolError(t *testing.T) {
	d := testDB(t)
	defer d.Close()

	task, err := d.CreateTask("planner liveness", "continue exploration", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)

	store := d.Exploration(task.ExplorationID)
	goalID, err := store.AddGoal(map[string]any{"text": "finish the fixture goal"}, "test")
	if err != nil {
		t.Fatal(err)
	}
	tools := NewToolSet(store, "planner")

	input := json.RawMessage(`{"intents":[{"summary":"continue from upstream","parent_ids":[` + formatID(goalID) + `]}]}`)
	result, err := tools.addIntent().Call(context.Background(), input, nil)
	if err != nil {
		t.Fatalf("add_intent call error = %v", err)
	}
	if !result.IsError {
		t.Fatalf("batch failure was reported as success: %s", result.Flatten())
	}
	for _, expected := range []string{"parent_id", "fact/finding"} {
		if !strings.Contains(result.Flatten(), expected) {
			t.Fatalf("tool error omits %q correction guidance: %s", expected, result.Flatten())
		}
	}

	active, err := store.HasActiveIntent()
	if err != nil {
		t.Fatal(err)
	}
	if active {
		t.Fatal("invalid batch created an active intent")
	}
	goals, err := store.ListByKind(db.KindGoal, 10)
	if err != nil || len(goals) != 1 || goals[0].State != "open" {
		t.Fatalf("goal=%+v err=%v, want one open goal after rejected batch", goals, err)
	}
}

func TestPlannerAddIntentCompletedIntentParentIsAccepted(t *testing.T) {
	d := testDB(t)
	defer d.Close()

	task, err := d.CreateTask("planner lineage", "continue from prior route", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)

	store := d.Exploration(task.ExplorationID)
	originID, err := store.OriginFactID()
	if err != nil || originID <= 0 {
		t.Fatalf("origin fact id=%d err=%v", originID, err)
	}
	parentID, err := store.AddIntent(map[string]any{"summary": "completed prior route"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Link(originID, db.RelDerivedFrom, parentID); err != nil {
		t.Fatal(err)
	}
	if err := store.SetIntentState(parentID, "done"); err != nil {
		t.Fatal(err)
	}
	tools := NewToolSet(store, "planner")
	input := json.RawMessage(`{"intents":[{"summary":"continue the completed route","parent_ids":[` + formatID(parentID) + `]}]}`)
	result, err := tools.addIntent().Call(context.Background(), input, nil)
	if err != nil || result.IsError {
		t.Fatalf("completed intent parent result error=%v toolError=%v detail=%s", err, result.IsError, result.Flatten())
	}
	var payload struct {
		IDs []int64 `json:"ids"`
	}
	if err := json.Unmarshal([]byte(result.Flatten()), &payload); err != nil {
		t.Fatalf("decode add_intent result %q: %v", result.Flatten(), err)
	}
	if len(payload.IDs) != 1 || payload.IDs[0] <= 0 {
		t.Fatalf("ids=%v, want one created intent", payload.IDs)
	}
	edges, err := store.Edges(100)
	if err != nil {
		t.Fatal(err)
	}
	linked := false
	for _, edge := range edges {
		if edge.From == parentID && edge.To == payload.IDs[0] && edge.Rel == db.RelDerivedFrom {
			linked = true
			break
		}
	}
	if !linked {
		t.Fatalf("new intent %d is missing derived_from edge from completed intent %d", payload.IDs[0], parentID)
	}
}

func TestPlannerAddIntentBatchPartialFailurePreservesIDsAndErrors(t *testing.T) {
	d := testDB(t)
	defer d.Close()

	task, err := d.CreateTask("planner partial liveness", "continue exploration", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)

	store := d.Exploration(task.ExplorationID)
	goalID, err := store.AddGoal(map[string]any{"text": "not a valid parent"}, "test")
	if err != nil {
		t.Fatal(err)
	}
	tools := NewToolSet(store, "planner")
	input := json.RawMessage(`{"intents":[{"summary":"valid top-level direction"},{"summary":"invalid derived direction","parent_ids":[` + formatID(goalID) + `]}]}`)
	result, err := tools.addIntent().Call(context.Background(), input, nil)
	if err != nil {
		t.Fatalf("add_intent call error = %v", err)
	}
	if result.IsError {
		t.Fatalf("partial success should retain its structured result: %s", result.Flatten())
	}
	var payload struct {
		IDs    []int64           `json:"ids"`
		Errors map[string]string `json:"errors"`
	}
	if err := json.Unmarshal([]byte(result.Flatten()), &payload); err != nil {
		t.Fatalf("decode add_intent result %q: %v", result.Flatten(), err)
	}
	if len(payload.IDs) != 2 || payload.IDs[0] <= 0 || payload.IDs[1] != 0 {
		t.Fatalf("ids=%v, want successful ID followed by zero", payload.IDs)
	}
	if message, ok := payload.Errors["1"]; !ok || !strings.Contains(message, "parent_id") {
		t.Fatalf("errors=%v, want actionable details for the rejected second item", payload.Errors)
	}
	active, err := store.HasActiveIntent()
	if err != nil || !active {
		t.Fatalf("active=%v err=%v, want valid partial item to remain claimable", active, err)
	}
}

func formatID(id int64) string {
	return strconv.FormatInt(id, 10)
}
