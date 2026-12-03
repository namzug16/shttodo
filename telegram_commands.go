package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"
)

const telegramHelpText = `Write freely. Ask "do I have to do something today?" or add a task: "deliver the report in 3 days".
/add skips the agent. Its markers go at the end of the first line:
  #group  !high or !low  @today @tomorrow @mon..@sun @YYYY-MM-DD
More lines become notes.

/add Review PRs #work !high @tomorrow
/habit Gym
/new_group work  add a group
/list  send the current reminder now
/clear delete the messages of the last 48 hours
/help  this text`

var telegramCommandMenu = []map[string]string{
	{"command": "add", "description": "Add a task: title #group !high @tomorrow"},
	{"command": "habit", "description": "Add a daily habit"},
	{"command": "new_group", "description": "Add a group: /new_group name"},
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
	// A new message cancels the preview that waits for confirmation, so an old button cannot run a forgotten action.
	if err := r.store.SetState(pendingActionKey, ""); err != nil {
		return "Error: " + err.Error()
	}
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
		if needsConfirmation(answer) {
			return r.askConfirmation(ctx, answer)
		}
		if isItemCommandReply(answer) {
			return r.runItemCommands(answer)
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
		if err != nil {
			return "Error: " + r.taskError(err, fields).Error()
		}
		return "Added to-do: " + taskSummary(task)
	case "/habit":
		title, notes, _ := strings.Cut(arguments, "\n")
		notes = strings.TrimSpace(notes)
		habit, err := r.store.CreateHabit(HabitFields{Title: &title, Notes: &notes})
		if err != nil {
			return "Error: " + err.Error()
		}
		return "Added habit: " + habit.Title
	case "/new_group":
		group, err := r.store.CreateGroup(strings.Trim(arguments, `"`))
		if err != nil {
			return "Error: " + err.Error()
		}
		return "Added group: " + group.Name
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

// needsConfirmation reports the agent replies that delete or overwrite data the chat cannot restore.
func needsConfirmation(answer string) bool {
	if strings.HasPrefix(answer, "EDIT task ") || strings.HasPrefix(answer, "TASK TO HABIT ") {
		return true
	}
	return isItemCommandReply(answer) && strings.Contains("\n"+answer, "\nDELETE ")
}

func isItemCommandReply(answer string) bool {
	verb, _, _ := strings.Cut(answer, " ")
	return verb == "DONE" || verb == "UNDONE" || verb == "DELETE"
}

// askConfirmation sends the preview with Confirm and Cancel buttons. The action waits in the state table,
// because a button holds only 64 bytes of data.
func (r *reminder) askConfirmation(ctx context.Context, answer string) string {
	preview, err := r.previewAction(answer)
	if err != nil {
		return "Error: " + err.Error()
	}
	buttons := inlineKeyboard{[][]inlineButton{{{"✅ Confirm", "confirm"}, {"✖️ Cancel", "cancel"}}}}
	var message telegramMessage
	if err := r.bot.call(ctx, "sendMessage", map[string]any{"chat_id": r.bot.chatID, "text": preview, "reply_markup": buttons}, &message); err != nil {
		return "Error: " + err.Error()
	}
	if err := r.store.SetState(pendingActionKey, fmt.Sprintf("%d\n%s", message.MessageID, answer)); err != nil {
		return "Error: " + err.Error()
	}
	return ""
}

// previewAction describes the agent's reply from the stored items, so the preview shows what will really change.
func (r *reminder) previewAction(answer string) (string, error) {
	if strings.HasPrefix(answer, "EDIT task ") {
		id, fields, err := parseTaskEdit(answer)
		if err != nil {
			return "", err
		}
		task, err := r.store.GetTask(id)
		if err != nil {
			return "", err
		}
		if err := r.store.validateTaskFields(fields); err != nil {
			return "", r.taskError(err, fields)
		}
		lines := []string{fmt.Sprintf("Change the to-do %q:", task.Title)}
		for _, change := range []struct {
			name  string
			value *string
		}{{"title", fields.Title}, {"group", fields.Group}, {"priority", fields.Priority}, {"due", fields.Due}, {"notes", fields.Notes}} {
			if change.value != nil {
				lines = append(lines, "  • "+change.name+": "+*change.value)
			}
		}
		return strings.Join(lines, "\n"), nil
	}
	if strings.HasPrefix(answer, "TASK TO HABIT ") {
		var id int64
		if _, err := fmt.Sscanf(answer, "TASK TO HABIT %d", &id); err != nil {
			return "", fmt.Errorf("the agent wrote %q", answer)
		}
		task, err := r.store.GetTask(id)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Make the to-do %q a daily habit? The to-do will be deleted.", task.Title), nil
	}
	actionsByVerb := map[string]string{"DONE": "Mark done", "UNDONE": "Mark not done", "DELETE": "Delete"}
	var lines []string
	for _, line := range strings.Split(answer, "\n") {
		var verb, kind string
		var id int64
		if _, err := fmt.Sscanf(line, "%s %s %d", &verb, &kind, &id); err != nil || actionsByVerb[verb] == "" {
			return "", fmt.Errorf("the agent wrote %q", line)
		}
		var title string
		var err error
		switch kind {
		case "task":
			var task Task
			task, err = r.store.GetTask(id)
			title, kind = task.Title, "to-do"
		case "habit":
			var habit Habit
			habit, err = r.store.GetHabit(id, "")
			title = habit.Title
		default:
			err = fmt.Errorf("the agent wrote %q", line)
		}
		if err != nil {
			return "", err
		}
		lines = append(lines, fmt.Sprintf("%s the %s %q", actionsByVerb[verb], kind, title))
	}
	return strings.Join(lines, "\n"), nil
}

// resolvePendingAction runs or cancels the action that waits for the preview with this message ID.
func (r *reminder) resolvePendingAction(previewMessageID int64, confirmed bool) string {
	pending, err := r.store.GetState(pendingActionKey)
	if err != nil {
		return "Error: " + err.Error()
	}
	storedMessageID, answer, _ := strings.Cut(pending, "\n")
	if storedMessageID != strconv.FormatInt(previewMessageID, 10) {
		return "This preview expired. Ask again."
	}
	// Clear it first, so a second tap cannot run the action twice.
	if err := r.store.SetState(pendingActionKey, ""); err != nil {
		return "Error: " + err.Error()
	}
	switch {
	case !confirmed:
		return "Cancelled ✖️"
	case strings.HasPrefix(answer, "EDIT task "):
		return r.editTask(answer)
	case strings.HasPrefix(answer, "TASK TO HABIT "):
		return r.convertTaskToHabit(answer)
	}
	return r.runItemCommands(answer)
}

// handleConfirmationButton adds the result to the preview. The edit removes the buttons.
func (r *reminder) handleConfirmationButton(ctx context.Context, query *telegramCallbackQuery) {
	result := r.resolvePendingAction(query.Message.MessageID, query.Data == "confirm")
	if err := r.bot.call(ctx, "answerCallbackQuery", map[string]any{"callback_query_id": query.ID}, nil); err != nil {
		log.Printf("reminder: %v", err)
	}
	edit := map[string]any{"chat_id": r.bot.chatID, "message_id": query.Message.MessageID, "text": query.Message.Text + "\n\n" + result}
	if err := r.bot.call(ctx, "editMessageText", edit, nil); err != nil {
		log.Printf("reminder: %v", err)
	}
}

// runItemCommands runs the agent's DONE, UNDONE and DELETE lines, such as "DELETE habit 1", one item per line.
func (r *reminder) runItemCommands(answer string) string {
	var replies []string
	for _, line := range strings.Split(answer, "\n") {
		var verb, kind string
		var id int64
		if _, err := fmt.Sscanf(line, "%s %s %d", &verb, &kind, &id); err != nil {
			replies = append(replies, fmt.Sprintf("Error: the agent wrote %q", line))
			continue
		}
		reply, err := r.runItemCommand(verb+" "+kind, id)
		if err != nil {
			reply = "Error: " + err.Error()
		}
		replies = append(replies, reply)
	}
	return strings.Join(replies, "\n")
}

func (r *reminder) runItemCommand(verbAndKind string, id int64) (string, error) {
	switch verbAndKind {
	case "DONE task":
		task, err := r.store.SetTaskDone(id, true)
		return "Done ✅ " + task.Title, err
	case "DONE habit":
		habit, err := r.store.SetHabitDone(id, "", true)
		return fmt.Sprintf("Done ✅ %s (streak %d)", habit.Title, habit.CurrentStreak), err
	case "UNDONE task":
		task, err := r.store.SetTaskDone(id, false)
		return "Not done ↩️ " + task.Title, err
	case "UNDONE habit":
		habit, err := r.store.SetHabitDone(id, "", false)
		return "Not done today ↩️ " + habit.Title, err
	case "DELETE task":
		task, err := r.store.DeleteTask(id)
		return "Deleted 🗑 " + task.Title, err
	case "DELETE habit":
		habit, err := r.store.DeleteHabit(id)
		return "Deleted 🗑 " + habit.Title, err
	}
	return "", fmt.Errorf("the agent wrote %q", fmt.Sprintf("%s %d", verbAndKind, id))
}

// parseTaskEdit reads the agent's "EDIT task <id> [new title] [markers]". Lines after the first replace the notes.
func parseTaskEdit(answer string) (int64, TaskFields, error) {
	firstLine, notes, _ := strings.Cut(answer, "\n")
	idText, changes, _ := strings.Cut(strings.TrimPrefix(firstLine, "EDIT task "), " ")
	id, err := strconv.ParseInt(idText, 10, 64)
	if err != nil {
		return 0, TaskFields{}, fmt.Errorf("the agent wrote %q", firstLine)
	}
	// The placeholder title lets parseTaskMessage read a line that has only markers.
	fields, err := parseTaskMessage("_ "+changes+"\n"+notes, time.Now())
	if err != nil {
		return 0, TaskFields{}, err
	}
	if title := strings.TrimPrefix(*fields.Title, "_ "); title == "_" {
		fields.Title = nil
	} else {
		fields.Title = &title
	}
	if fields == (TaskFields{}) {
		return 0, TaskFields{}, fmt.Errorf("the agent changed nothing: %q", firstLine)
	}
	return id, fields, nil
}

func (r *reminder) editTask(answer string) string {
	id, fields, err := parseTaskEdit(answer)
	if err != nil {
		return "Error: " + err.Error()
	}
	task, err := r.store.UpdateTask(id, fields)
	if err != nil {
		return "Error: " + r.taskError(err, fields).Error()
	}
	return "Changed to-do: " + taskSummary(task)
}

// taskError replaces the CLI hint of a missing group with the Telegram command.
func (r *reminder) taskError(err error, fields TaskFields) error {
	var apiErr *apiError
	if errors.As(err, &apiErr) && apiErr.Code == "not_found" && fields.Group != nil && strings.HasPrefix(apiErr.Message, "group") {
		return fmt.Errorf("group %q does not exist. Groups: %s. Add it with /new_group %s", *fields.Group, r.groupNames(), *fields.Group)
	}
	return err
}

// taskSummary returns "Title (group, high, due YYYY-MM-DD)".
func taskSummary(task Task) string {
	details := []string{task.Group}
	if task.Priority != "normal" {
		details = append(details, task.Priority)
	}
	if task.Due != "" {
		details = append(details, "due "+task.Due)
	}
	return fmt.Sprintf("%s (%s)", task.Title, strings.Join(details, ", "))
}

// convertTaskToHabit runs the agent's "TASK TO HABIT <id>": it creates the habit before it deletes the task, so a failure loses nothing.
func (r *reminder) convertTaskToHabit(answer string) string {
	var id int64
	if _, err := fmt.Sscanf(answer, "TASK TO HABIT %d", &id); err != nil {
		return fmt.Sprintf("Error: the agent wrote %q", answer)
	}
	task, err := r.store.GetTask(id)
	if err != nil {
		return "Error: " + err.Error()
	}
	habit, err := r.store.CreateHabit(HabitFields{Title: &task.Title, Notes: &task.Notes})
	if err != nil {
		return "Error: " + err.Error()
	}
	if _, err := r.store.DeleteTask(id); err != nil {
		return "Added habit: " + habit.Title + "\nError: " + err.Error()
	}
	return "Changed to-do to habit: " + habit.Title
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

// chatPrompt lets the agent answer from the items or reply with one command, such as "ADD <task line>",
// so a new or changed task still goes through parseTaskMessage validation.
func (r *reminder) chatPrompt(message string) (string, error) {
	pendingItems, err := r.render(true)
	if err != nil {
		return "", err
	}
	if pendingItems == "" {
		pendingItems = "(nothing pending)"
	}
	doneTodayItems, err := r.doneTodayItems()
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`You are the assistant of the user's personal task manager. The user wrote the message below on Telegram.
The user sends most messages to capture to-dos. A message such as "research X", "buy milk" or "call mom" is a to-do
for the user, not a request to you: add it. Never do the work of a to-do and never refuse one.

If the message is not clearly one of the other cases below, it is a one-time to-do. Output only one task in this syntax:
ADD title [#group] [!high|!low] [@YYYY-MM-DD]
The markers go at the end. Use only these groups: %s. Leave out #group if none fits.
Use @YYYY-MM-DD for a deadline, computed from today. Use !high only if the message says it is urgent or important.
Write the title in the language of the message. Extra details go on the next lines as notes.

If the message asks to add a habit, something to do every day, output only:
HABIT title

If the message asks to change a pending to-do, output only its ID and what changes: a new title, markers, or both.
EDIT task 3 [new title] [#group] [!high|!normal|!low] [@YYYY-MM-DD]
New notes go on the next lines. They replace the old notes.

If the message asks to make a pending to-do a habit, output only:
TASK TO HABIT 3

If the message says that the user did items, did not do them after all, or wants to delete them,
output only one line per item:
DONE task 3
UNDONE habit 1
DELETE task 4
Use DELETE only if the message clearly asks to delete, remove or forget the item.
UNDONE is only for the done today items.

Take the kind and ID from the brackets.

If the message is a question about the items, answer it from the items. Be short and direct. Use the language of the message.
Plain text only, no Markdown. Do not invent items. Do not show the bracketed IDs to the user.
To add a group, tell the user to send /new_group name. For other changes, such as habit edits, tell the user to use the CLI.

Now: %s

Pending items:
%s

Done today:
%s

Message:
%s`, r.groupNames(), time.Now().Format("Monday 2006-01-02 15:04"), pendingItems, doneTodayItems, message), nil
}

// doneTodayItems lists the items the user completed today, with IDs, so the agent can undo a wrong DONE.
func (r *reminder) doneTodayItems() (string, error) {
	habits, err := r.store.ListHabits()
	if err != nil {
		return "", err
	}
	tasks, err := r.store.ListTasks("", true)
	if err != nil {
		return "", err
	}
	var lines []string
	for _, habit := range habits {
		if habit.DoneToday {
			lines = append(lines, fmt.Sprintf("  • [habit %d] %s", habit.ID, habit.Title))
		}
	}
	for _, task := range tasks {
		if task.CompletedAt == nil {
			continue
		}
		// completed_at is UTC; the day is the local one, as in todayDate.
		if completedAt, err := time.Parse(time.RFC3339, *task.CompletedAt); err == nil && completedAt.Local().Format(dateLayout) == todayDate() {
			lines = append(lines, fmt.Sprintf("  • [task %d] %s", task.ID, task.Title))
		}
	}
	if len(lines) == 0 {
		return "(nothing)", nil
	}
	return strings.Join(lines, "\n"), nil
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
			if !validPriorities[value] {
				return fields, fmt.Errorf("unknown priority marker %s: use !high, !normal or !low", word)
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
