package main

import (
	"strings"
	"testing"
	"time"
)

func TestParseTaskMessage(t *testing.T) {
	wednesday := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	valueOf := func(value *string) string {
		if value == nil {
			return "<nil>"
		}
		return *value
	}
	cases := []struct {
		message                                     string
		wantTitle, wantGroup, wantPriority, wantDue string
		wantNotes                                   string
	}{
		{"Buy milk", "Buy milk", "<nil>", "<nil>", "<nil>", "<nil>"},
		{"Review PRs #work !high @tomorrow", "Review PRs", "work", "high", "2026-11-26", "<nil>"},
		{"Fix #1 priority bug #work", "Fix #1 priority bug", "work", "<nil>", "<nil>", "<nil>"},
		{"Call mom @wed", "Call mom", "<nil>", "<nil>", "2026-12-02", "<nil>"},
		{"Pay rent @fri !low", "Pay rent", "<nil>", "low", "2026-11-27", "<nil>"},
		{"Ship it @2026-12-24\nask finance first\nthen deploy", "Ship it", "<nil>", "<nil>", "2026-12-24", "ask finance first\nthen deploy"},
		{"#work", "#work", "<nil>", "<nil>", "<nil>", "<nil>"},
		{"Relax !normal", "Relax", "<nil>", "normal", "<nil>", "<nil>"},
	}
	for _, testCase := range cases {
		fields, err := parseTaskMessage(testCase.message, wednesday)
		if err != nil {
			t.Errorf("%q: %v", testCase.message, err)
			continue
		}
		got := []string{valueOf(fields.Title), valueOf(fields.Group), valueOf(fields.Priority), valueOf(fields.Due), valueOf(fields.Notes)}
		want := []string{testCase.wantTitle, testCase.wantGroup, testCase.wantPriority, testCase.wantDue, testCase.wantNotes}
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("%q: got %q, want %q", testCase.message, got, want)
		}
	}

	for _, invalid := range []string{"x !urgent", "x @someday", "x #a #b", "x @2026-13-01"} {
		if _, err := parseTaskMessage(invalid, wednesday); err == nil {
			t.Errorf("%q: expected an error", invalid)
		}
	}
}

func TestHandleTextMessage(t *testing.T) {
	r := &reminder{store: newTestStore(t)}
	if _, err := r.store.CreateGroup("work"); err != nil {
		t.Fatal(err)
	}
	cases := []struct{ message, wantReply string }{
		{"/add@shttodo_bot Review #work", "Added to-do: Review (work)"},
		{"/add Plan !high #nope", `Error: group "nope" does not exist. Groups: master, work. Add it with /new_group nope`},
		{`/new_group "home"`, "Added group: home"},
		{"/new_group Home Office", `Error: invalid group name "Home Office": use 1-32 characters of a-z, 0-9 and -`},
		{"/habit Gym\nevery morning", "Added habit: Gym"},
		{"/add", "Error: the title is empty"},
		{"/bogus", "Unknown command /bogus. Send /help."},
	}
	for _, testCase := range cases {
		if got := r.handleTextMessage(t.Context(), testCase.message, 0); got != testCase.wantReply {
			t.Errorf("%q: got %q, want %q", testCase.message, got, testCase.wantReply)
		}
	}
	habit, _ := r.store.GetHabit(1, "")
	if habit.Notes != "every morning" {
		t.Errorf("habit notes: got %q", habit.Notes)
	}
}

func TestHandleTextMessageWithAgent(t *testing.T) {
	r := &reminder{store: newTestStore(t), agentCommand: `grep -q "deliver x in three days" && echo "ADD Deliver X @2027-06-01"`}
	if got, want := r.handleTextMessage(t.Context(), "i have to deliver x in three days", 0), "Added to-do: Deliver X (master, due 2027-06-01)"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := r.handleTextMessage(t.Context(), "/add Exact title", 0), "Added to-do: Exact title (master)"; got != want {
		t.Errorf("/add must skip the agent: got %q, want %q", got, want)
	}
	// The agent sees the pending items and its answer goes back as the reply.
	r.agentCommand = `awk '/\[task 1\] Deliver X \(due 2027-06-01\)/{a=1} /\[task 2\] Exact title/{b=1} END{if (!(a && b)) exit 1; print "Deliver X first."}'`
	if got, want := r.handleTextMessage(t.Context(), "what do i have to do?", 0), "Deliver X first."; got != want {
		t.Errorf("answer: got %q, want %q", got, want)
	}
	r.agentCommand = `printf 'DONE task 1\nDONE task 99'`
	if got, want := r.handleTextMessage(t.Context(), "i delivered x", 0), "Done ✅ Deliver X\nError: task 99 does not exist"; got != want {
		t.Errorf("done: got %q, want %q", got, want)
	}
	// The agent sees the items done today and can undo them.
	r.agentCommand = `awk '/^Done today:/{d=1} d && /\[task 1\] Deliver X/{f=1} END{if (!f) exit 1; print "UNDONE task 1"}'`
	if got, want := r.handleTextMessage(t.Context(), "oops, i did not deliver x", 0), "Not done ↩️ Deliver X"; got != want {
		t.Errorf("undone: got %q, want %q", got, want)
	}
	r.agentCommand = "echo HABIT Gym"
	if got, want := r.handleTextMessage(t.Context(), "add the gym as a habit", 0), "Added habit: Gym"; got != want {
		t.Errorf("habit: got %q, want %q", got, want)
	}
	r.agentCommand = "exit 1"
	if got := r.handleTextMessage(t.Context(), "anything", 0); !strings.HasPrefix(got, "Error: agent command") {
		t.Errorf("failing agent: got %q", got)
	}
}

func TestNeedsConfirmation(t *testing.T) {
	cases := map[string]bool{
		"EDIT task 1 @tomorrow":        true,
		"TASK TO HABIT 2":              true,
		"DELETE task 3":                true,
		"DONE task 1\nDELETE task 3":   true,
		"DONE task 1\nUNDONE habit 2":  false,
		"ADD Review\nDELETE old notes": false,
		"HABIT Gym":                    false,
		"You have two to-dos.":         false,
	}
	for answer, want := range cases {
		if got := needsConfirmation(answer); got != want {
			t.Errorf("needsConfirmation(%q) = %v, want %v", answer, got, want)
		}
	}
}

func TestConfirmedActions(t *testing.T) {
	r := &reminder{store: newTestStore(t)}
	for _, line := range []string{"/add Deliver X @2027-06-01", "/add Exact title", "/habit Gym"} {
		r.handleTextMessage(t.Context(), line, 0)
	}
	// confirm runs an agent reply the way the Confirm button does.
	confirm := func(answer string) (preview, result string) {
		preview, err := r.previewAction(answer)
		if err != nil {
			return "Error: " + err.Error(), ""
		}
		if err := r.store.SetState(pendingActionKey, "7\n"+answer); err != nil {
			t.Fatal(err)
		}
		return preview, r.resolvePendingAction(7, true)
	}
	cases := []struct{ answer, wantPreview, wantResult string }{
		{"EDIT task 1 !high @2027-07-01\nask finance",
			"Change the to-do \"Deliver X\":\n  • priority: high\n  • due: 2027-07-01\n  • notes: ask finance",
			"Changed to-do: Deliver X (master, high, due 2027-07-01)"},
		{"EDIT task 1 Deliver Y", "Change the to-do \"Deliver X\":\n  • title: Deliver Y", "Changed to-do: Deliver Y (master, high, due 2027-07-01)"},
		{"EDIT task 1", `Error: the agent changed nothing: "EDIT task 1"`, ""},
		{"EDIT task 1 #nope", `Error: group "nope" does not exist. Groups: master. Add it with /new_group nope`, ""},
		{"TASK TO HABIT 2", `Make the to-do "Exact title" a daily habit? The to-do will be deleted.`, "Changed to-do to habit: Exact title"},
		{"DONE habit 1\nDELETE task 99", "Error: task 99 does not exist", ""},
		{"DONE habit 1\nDELETE task 1", "Mark done the habit \"Gym\"\nDelete the to-do \"Deliver Y\"", "Done ✅ Gym (streak 1)\nDeleted 🗑 Deliver Y"},
	}
	for _, testCase := range cases {
		preview, result := confirm(testCase.answer)
		if preview != testCase.wantPreview || result != testCase.wantResult {
			t.Errorf("%q: got %q / %q, want %q / %q", testCase.answer, preview, result, testCase.wantPreview, testCase.wantResult)
		}
	}
	if task, err := r.store.GetTask(2); err == nil {
		t.Errorf("task to habit: the task must be deleted, got %v", task)
	}

	pending := func() {
		if err := r.store.SetState(pendingActionKey, "8\nDELETE habit 1"); err != nil {
			t.Fatal(err)
		}
	}
	pending()
	if got := r.resolvePendingAction(5, true); got != "This preview expired. Ask again." {
		t.Errorf("old button: got %q", got)
	}
	if got := r.resolvePendingAction(8, false); got != "Cancelled ✖️" {
		t.Errorf("cancel: got %q", got)
	}
	if got := r.resolvePendingAction(8, true); got != "This preview expired. Ask again." {
		t.Errorf("tap after cancel: got %q", got)
	}
	pending()
	r.handleTextMessage(t.Context(), "/help", 0)
	if got := r.resolvePendingAction(8, true); got != "This preview expired. Ask again." {
		t.Errorf("a new message must cancel the preview: got %q", got)
	}
	if _, err := r.store.GetHabit(1, ""); err != nil {
		t.Errorf("the habit must still exist: %v", err)
	}
}

func TestClearBatches(t *testing.T) {
	batches := clearBatches(250, 1000)
	if len(batches) != 3 || batches[0][0] != 151 || batches[0][99] != 250 || batches[2][0] != 1 || batches[2][49] != 50 {
		t.Errorf("clearBatches(250, 1000) = %v", batches)
	}
	batches = clearBatches(5000, 150)
	if len(batches) != 2 || batches[1][0] != 4851 || len(batches[1]) != 50 {
		t.Errorf("clearBatches(5000, 150) = %v", batches)
	}
}
