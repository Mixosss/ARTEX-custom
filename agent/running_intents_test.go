package agent

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

func TestGraphOverviewIncludesRunningIntentsBeyondRecentHistoryWindow(t *testing.T) {
	d := testDB(t)
	defer d.Close()
	task, err := d.CreateTask("running intents view", "keep active work visible", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	store := d.Exploration(task.ExplorationID)
	oldRunningID, err := store.AddIntent(map[string]any{"summary": "older work still running"}, 5, nil, "worker")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := store.ClaimIntent(oldRunningID, "worker-1"); err != nil || !ok {
		t.Fatalf("claim old intent: ok=%v err=%v", ok, err)
	}
	for i := 0; i < 305; i++ {
		id, err := store.AddIntent(map[string]any{"summary": "newer terminal fixture"}, 1, nil, "planner")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SetIntentState(id, "done"); err != nil {
			t.Fatal(err)
		}
	}
	data := NewToolSet(store, "planner").graphOverviewData()
	running, ok := data["running_intents"]
	if !ok {
		t.Fatal("overview missing running_intents")
	}
	serialized, err := json.Marshal(running)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(serialized), "older work still running") {
		t.Fatalf("old running intent was truncated from overview: %s", serialized)
	}
	if !strings.Contains(string(serialized), strconv.FormatInt(oldRunningID, 10)) {
		t.Fatalf("old running intent id %d missing from overview: %s", oldRunningID, serialized)
	}
}
