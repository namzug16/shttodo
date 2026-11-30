package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

const telegramHelpText = `Write freely. Ask "do I have to do something today?" or add a task: "deliver the report in 3 days".
/add skips the agent. Its markers go at the end of the first line:
  #group  !high or !low  @today @tomorrow @mon..@sun @YYYY-MM-DD
More lines become notes.

/add Review PRs #work !high @tomorrow
/habit Gym
/list  send the current reminder now
/clear delete the messages of the last 48 hours
/help  this text`

var telegramCommandMenu = []map[string]string{
	{"command": "add", "description": "Add a task: title #group !high @tomorrow"},
	{"command": "habit", "description": "Add a daily habit"},
	{"command": "list", "description": "Send the current reminder now"},
	{"command": "clear", "description": "Delete the messages of the last 48 hours"},
	{"command": "help", "description": "Show the syntax"},
}

const clearMessageLimit = 1000

var weekdaysByMarker = map[string]time.Weekday{
	"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday,
	"thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday,
}

func (r *reminder) reply(ctx context.Context, text string) {
	if text == "" {
		return
	}
	if err := r.bot.call(ctx, "sendMessage", map[string]any{"chat_id": r.bot.chatID, "text": text}, nil); err != nil {
		log.Printf("reminder: %v", err)
	}
}

// handleTextMessage returns the reply. Plain text without a command goes to the agent.
func (r *reminder) handleTextMessage(ctx context.Context, text string, messageID int64) string {
	text = strings.TrimSpace(text)
	command, arguments := "/add", text
	if strings.HasPrefix(text, "/") {
		if index := strings.IndexAny(text, " \n"); index >= 0 {
			command, arguments = text[:index], strings.TrimSpace(text[index:])
		} else {
			command, arguments = text, ""
		}
		// Telegram adds @botname to commands in group chats.
		command, _, _ = strings.Cut(command, "@")
	}

	if !strings.HasPrefix(text, "/") {
		prompt, err := r.chatPrompt(text)
		if err != nil {
			return "Error: " + err.Error()
		}
		// shortcut: updates wait while the agent runs; move it to a goroutine if that gets annoying.
		answer, err := runAgent(ctx, r.agentCommand, prompt)
		if err != nil {
			return "Error: " + err.Error() + "\nUse /add to skip the agent."
		}
		if strings.HasPrefix(answer, "DONE ") {
			return r.markDone(answer)
		}
		if habitTitle, isHabit := strings.CutPrefix(answer, "HABIT "); isHabit {
			command, arguments = "/habit", habitTitle
		} else if taskLine, isTask := strings.CutPrefix(answer, "ADD "); isTask {
			arguments = taskLine
		} else {
			return answer
		}
	}

	switch command {
	case "/add":
		fields, err := parseTaskMessage(arguments, time.Now())
		if err != nil {
			return "Error: " + err.Error()
		}
		task, err := r.store.CreateTask(fields)
		var apiErr *apiError
		if errors.As(err, &apiErr) && apiErr.Code == "not_found" && fields.Group != nil {
			return fmt.Sprintf("Error: group %q does not exist. Groups: %s", *fields.Group, r.groupNames())
		}
		if err != nil {
			return "Error: " + err.Error()
		}
		details := []string{task.Group}
		if task.Priority != "normal" {
			details = append(details, task.Priority)
		}
		if task.Due != "" {
			details = append(details, "due "+task.Due)
		}
		return fmt.Sprintf("Added to-do: %s (%s)", task.Title, strings.Join(details, ", "))
	case "/habit":
		title, notes, _ := strings.Cut(arguments, "\n")
		notes = strings.TrimSpace(notes)
		habit, err := r.store.CreateHabit(HabitFields{Title: &title, Notes: &notes})
		if err != nil {
			return "Error: " + err.Error()
		}
		return "Added habit: " + habit.Title
	case "/list":
		sent, err := r.send(ctx, false)
		if err != nil {
			return "Error: " + err.Error()
		}
		if !sent {
			return "Nothing pending ✅"
		}
		return ""
	case "/clear":
		if err := r.clearChat(ctx, messageID); err != nil {
			return "Error: " + err.Error()
		}
		return ""
	case "/help", "/start":
		return telegramHelpText
	}
	return "Unknown command " + command + ". Send /help."
}

// markDone runs the agent's "DONE task <id>" and "DONE habit <id>" lines, one item per line.
func (r *reminder) markDone(answer string) string {
	var replies []string
	for _, line := range strings.Split(answer, "\n") {
		var kind string
		var id int64
		if _, err := fmt.Sscanf(line, "DONE %s %d", &kind, &id); err != nil {
			replies = append(replies, fmt.Sprintf("Error: the agent wrote %q", line))
			continue
		}
		switch kind {
		case "task":
			task, err := r.store.SetTaskDone(id, true)
			if err != nil {
				replies = append(replies, "Error: "+err.Error())
				continue
			}
			replies = append(replies, "Done ✅ "+task.Title)
		case "habit":
			habit, err := r.store.SetHabitDone(id, "", true)
			if err != nil {
				replies = append(replies, "Error: "+err.Error())
				continue
			}
			replies = append(replies, fmt.Sprintf("Done ✅ %s (streak %d)", habit.Title, habit.CurrentStreak))
		default:
			replies = append(replies, fmt.Sprintf("Error: the agent wrote %q", line))
		}
	}
	return strings.Join(replies, "\n")
}

// clearChat deletes the clearMessageLimit messages up to and including lastMessageID.
// shortcut: the bot keeps no message log, so it deletes by ID range; Telegram skips missing IDs
// and refuses messages older than 48 hours. Store the sent IDs if the range misses messages.
func (r *reminder) clearChat(ctx context.Context, lastMessageID int64) error {
	for _, messageIDs := range clearBatches(lastMessageID, clearMessageLimit) {
		if err := r.bot.call(ctx, "deleteMessages", map[string]any{"chat_id": r.bot.chatID, "message_ids": messageIDs}, nil); err != nil {
			log.Printf("clear: %v", err)
		}
	}
	return r.store.SetState(lastReminderMessageKey, "")
}

// clearBatches splits the limit IDs up to lastMessageID into batches of 100, the deleteMessages maximum. IDs start at 1.
func clearBatches(lastMessageID, limit int64) [][]int64 {
	var batches [][]int64
	firstMessageID := max(lastMessageID-limit+1, 1)
	for batchEnd := lastMessageID; batchEnd >= firstMessageID; batchEnd -= 100 {
		var batch []int64
		for messageID := max(batchEnd-99, firstMessageID); messageID <= batchEnd; messageID++ {
			batch = append(batch, messageID)
		}
		batches = append(batches, batch)
	}
	return batches
}

// chatPrompt lets the agent either answer from the pending items or return "ADD <task line>",
// so a new task still goes through parseTaskMessage validation.
func (r *reminder) chatPrompt(message string) (string, error) {
	pendingItems, err := r.render(true)
	if err != nil {
		return "", err
	}
	if pendingItems == "" {
		pendingItems = "(nothing pending)"
	}
	return fmt.Sprintf(`You are the assistant of the user's personal task manager. The user wrote the message below on Telegram.

If the message asks to add, remember or schedule a one-time to-do, output only one task in this syntax:
ADD title [#group] [!high|!low] [@YYYY-MM-DD]
The markers go at the end. Use only these groups: %s. Leave out #group if none fits.
Use @YYYY-MM-DD for a deadline, computed from today. Use !high only if the message says it is urgent or important.
Write the title in the language of the message. Extra details go on the next lines as notes.

If the message asks to add a habit, something to do every day, output only:
HABIT title

If the message says that the user did one or more pending items, output only one line per item,
with the kind and ID from the brackets in the pending items:
DONE task 3
DONE habit 1

Otherwise, answer the message from the pending items. Be short and direct. Use the language of the message.
Plain text only, no Markdown. Do not invent items. Do not show the bracketed IDs to the user.
You cannot change or delete items: for that, tell the user to use the CLI.

Now: %s

Pending items:
%s

Message:
%s`, r.groupNames(), time.Now().Format("Monday 2006-01-02 15:04"), pendingItems, message), nil
}

func (r *reminder) groupNames() string {
	groups, err := r.store.ListGroups()
	if err != nil {
		return "unknown"
	}
	names := make([]string, len(groups))
	for index, group := range groups {
		names[index] = group.Name
	}
	return strings.Join(names, ", ")
}

// parseTaskMessage reads "title [#group] [!high|!low] [@date]" on the first line; more lines are notes.
// Markers count only at the end, so titles can contain #, ! and @.
func parseTaskMessage(text string, now time.Time) (TaskFields, error) {
	firstLine, notes, _ := strings.Cut(strings.TrimSpace(text), "\n")
	words := strings.Fields(firstLine)
	var fields TaskFields
	for len(words) > 1 {
		word := words[len(words)-1]
		if len(word) < 2 || !strings.ContainsRune("#!@", rune(word[0])) {
			break
		}
		value := word[1:]
		var target **string
		switch word[0] {
		case '#':
			target = &fields.Group
		case '!':
			if value != "high" && value != "low" {
				return fields, fmt.Errorf("unknown priority marker %s: use !high or !low", word)
			}
			target = &fields.Priority
		case '@':
			due, err := resolveDueMarker(value, now)
			if err != nil {
				return fields, err
			}
			value = due
			target = &fields.Due
		}
		if *target != nil {
			return fields, fmt.Errorf("marker %s is given twice", word[:1])
		}
		*target = &value
		words = words[:len(words)-1]
	}
	if len(words) == 0 {
		return fields, errors.New("the title is empty")
	}
	title := strings.Join(words, " ")
	fields.Title = &title
	if notes = strings.TrimSpace(notes); notes != "" {
		fields.Notes = &notes
	}
	return fields, nil
}

// resolveDueMarker accepts today, tomorrow, a weekday (the next one, never today) or YYYY-MM-DD.
func resolveDueMarker(value string, now time.Time) (string, error) {
	switch value = strings.ToLower(value); value {
	case "today":
		return now.Format(dateLayout), nil
	case "tomorrow":
		return now.AddDate(0, 0, 1).Format(dateLayout), nil
	}
	if weekday, found := weekdaysByMarker[value]; found {
		daysAhead := (int(weekday) - int(now.Weekday()) + 7) % 7
		if daysAhead == 0 {
			daysAhead = 7
		}
		return now.AddDate(0, 0, daysAhead).Format(dateLayout), nil
	}
	if validateDate(value) != nil {
		return "", fmt.Errorf("unknown date @%s: use @today, @tomorrow, @mon..@sun or @YYYY-MM-DD", value)
	}
	return value, nil
}
