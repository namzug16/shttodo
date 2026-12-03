package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestNextReminderTime(t *testing.T) {
	location := time.FixedZone("test", -6*3600)
	cases := []struct {
		now      time.Time
		interval int
		want     time.Time
	}{
		{time.Date(2026, 3, 10, 9, 15, 0, 0, location), 60, time.Date(2026, 3, 10, 10, 0, 0, 0, location)},
		{time.Date(2026, 3, 10, 9, 0, 0, 0, location), 60, time.Date(2026, 3, 10, 10, 0, 0, 0, location)},
		{time.Date(2026, 3, 10, 9, 15, 0, 0, location), 30, time.Date(2026, 3, 10, 9, 30, 0, 0, location)},
		{time.Date(2026, 3, 10, 23, 30, 0, 0, location), 60, time.Date(2026, 3, 11, 0, 0, 0, 0, location)},
	}
	for _, testCase := range cases {
		if got := nextReminderTime(testCase.now, testCase.interval); !got.Equal(testCase.want) {
			t.Errorf("nextReminderTime(%v, %d) = %v, want %v", testCase.now, testCase.interval, got, testCase.want)
		}
	}
}

func TestActiveHours(t *testing.T) {
	at := func(hour int) time.Time { return time.Date(2026, 3, 10, hour, 0, 0, 0, time.UTC) }
	if !withinActiveHours(at(9), 9, 21) || !withinActiveHours(at(21), 9, 21) || withinActiveHours(at(22), 9, 21) || withinActiveHours(at(8), 9, 21) {
		t.Error("normal window is wrong")
	}
	if !withinActiveHours(at(23), 22, 6) || !withinActiveHours(at(6), 22, 6) || withinActiveHours(at(12), 22, 6) {
		t.Error("wrapping window is wrong")
	}
	if _, _, err := parseActiveHours("09-21"); err != nil {
		t.Error(err)
	}
	for _, invalid := range []string{"9", "09-24", "a-b", ""} {
		if _, _, err := parseActiveHours(invalid); err == nil {
			t.Errorf("parseActiveHours(%q) accepted invalid input", invalid)
		}
	}
}

func TestBuildReminder(t *testing.T) {
	habits := []Habit{{ID: 1, Title: "Gym"}, {ID: 2, Title: "Read", DoneToday: true}}
	tasks := []Task{
		{ID: 12, Title: "Review PRs", Group: "forte", Priority: "high", Due: "2026-03-09"},
		{ID: 3, Title: "Pay invoice", Group: "master", Priority: "normal", Due: "2026-03-10"},
	}
	text := buildReminder(habits, tasks, "2026-03-10", false)
	want := "🔁 Habits for today\n  • Gym\n\n📋 To-dos in forte\n  • ⚠️ Review PRs (high, overdue since 2026-03-09)\n\n📋 To-dos in master\n  • 📅 Pay invoice (due today)"
	if text != want {
		t.Errorf("text:\n%s\nwant:\n%s", text, want)
	}
	if text := buildReminder(habits, tasks, "2026-03-10", true); !strings.Contains(text, "• [habit 1] Gym") || !strings.Contains(text, "• [task 12] ⚠️ Review PRs") {
		t.Errorf("missing IDs for the agent:\n%s", text)
	}

	if text := buildReminder(habits[1:], nil, "2026-03-10", false); text != "" {
		t.Errorf("expected empty reminder, got %q", text)
	}
}

func TestBuildReminderLimits(t *testing.T) {
	var tasks []Task
	for id := 1; id <= 80; id++ {
		tasks = append(tasks, Task{ID: int64(id), Title: strings.Repeat("x", 200), Group: "master"})
	}
	text := buildReminder(nil, tasks, "2026-03-10", false)
	if len(text) > 4096 {
		t.Fatalf("over the Telegram limit: %d bytes", len(text))
	}
	shown := strings.Count(text, "•")
	if !strings.HasSuffix(text, fmt.Sprintf("+%d more", 80-shown)) {
		t.Fatalf("missing overflow line: %q", text[len(text)-20:])
	}
}

func TestRunAgent(t *testing.T) {
	output, err := runAgent(t.Context(), "tr a-z A-Z", "pending items")
	if err != nil || output != "PENDING ITEMS" {
		t.Errorf("runAgent = %q, %v", output, err)
	}
	if _, err := runAgent(t.Context(), "echo boom >&2; exit 3", ""); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("failing command error = %v", err)
	}
	if _, err := runAgent(t.Context(), "true", ""); err == nil {
		t.Error("empty output must fail")
	}
}

func TestBuildNag(t *testing.T) {
	tasks := []Task{
		{Title: "Late", Due: "2026-03-09"},
		{Title: "Today", Due: "2026-03-10"},
		{Title: "Later", Due: "2026-03-11"},
		{Title: "No deadline"},
	}
	if got := buildNag(tasks, "2026-03-10", 10); !strings.Contains(got, "Late (overdue since 2026-03-09)") || strings.Contains(got, "Today") || strings.Contains(got, "Later") {
		t.Errorf("before 18:00: got %q", got)
	}
	if got := buildNag(tasks, "2026-03-10", 18); !strings.Contains(got, "Today (due today)") || strings.Contains(got, "Later") || strings.Contains(got, "No deadline") {
		t.Errorf("from 18:00: got %q", got)
	}
	if got := buildNag(tasks[2:], "2026-03-10", 20); got != "" {
		t.Errorf("nothing late: got %q", got)
	}
}
