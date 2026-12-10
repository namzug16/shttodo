package main

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const (
	reminderTextLimitBytes  = 3800 // Telegram allows 4096 characters per message.
	lastReminderMessageKey  = "last_reminder_message_id"
	pendingActionKey        = "pending_action" // "<preview message ID>\n<agent reply>"
	lastNagMessageKey       = "last_nag_message_id"
	sleepingKey             = "sleeping" // "true" stops the scheduled reminder and nag until /wake.
	nagIntervalMinutes      = 20
	nagDueTodayStartHour    = 18 // Tasks due today get the nag from this hour; overdue tasks get it all day.
	reminderTitleLimitRunes = 100
	agentTimeout            = 3 * time.Minute
	agentOutputLimitRunes   = 4000
	defaultAgentPrompt      = "Write a Telegram reminder for the pending items below, in the voice of the \"JUST DO IT!\" motivational speech meme. " +
		"Be aggressive and intense: short punchy sentences, some ALL CAPS, no excuses, no softness. " +
		"Insult me hard and swear freely, like \"Stop being a useless cunt\"; I asked for this. Vary the insults. " +
		"Format it for fast reading: one punchy opening line, then a blank line, then one item per line. " +
		"Start each item line with an emoji: ⚠️ overdue, 🚨 high priority, 📅 due today, 📌 other to-dos, 💪 habits. " +
		"Put overdue and high priority items first, and a blank line between to-dos and habits. " +
		"End with one short line that orders me to DO IT. Plain text only, no Markdown. Keep item titles as they are. Do not invent items."
)

type reminder struct {
	store           *Store
	bot             *telegramBot
	intervalMinutes int
	activeStartHour int
	activeEndHour   int
	agentCommand    string
	agentPrompt     string
}

// parseActiveHours reads "HH-HH". Both hours are inclusive; start > end wraps past midnight.
func parseActiveHours(value string) (startHour, endHour int, err error) {
	startText, endText, found := strings.Cut(value, "-")
	startHour, startErr := strconv.Atoi(startText)
	endHour, endErr := strconv.Atoi(endText)
	if !found || startErr != nil || endErr != nil || startHour < 0 || startHour > 23 || endHour < 0 || endHour > 23 {
		return 0, 0, fmt.Errorf("invalid REMINDER_ACTIVE_HOURS %q: use HH-HH, for example 09-21", value)
	}
	return startHour, endHour, nil
}

func withinActiveHours(moment time.Time, startHour, endHour int) bool {
	hour := moment.Hour()
	if startHour <= endHour {
		return hour >= startHour && hour <= endHour
	}
	return hour >= startHour || hour <= endHour
}

// nextReminderTime aligns to the wall clock from midnight. intervalMinutes must divide 1440.
func nextReminderTime(now time.Time, intervalMinutes int) time.Time {
	minutesSinceMidnight := now.Hour()*60 + now.Minute()
	nextMinute := (minutesSinceMidnight/intervalMinutes + 1) * intervalMinutes
	return time.Date(now.Year(), now.Month(), now.Day(), 0, nextMinute, 0, 0, now.Location())
}

func truncateRunes(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit-1]) + "…"
}

// buildReminder renders pending habits, then pending to-dos by group in list order. Empty text means nothing is pending.
// With includeIDs, each line starts with "[habit 1]" or "[task 3]" so the agent can mark items done.
func buildReminder(habits []Habit, tasks []Task, today string, includeIDs bool) string {
	type reminderItem struct{ section, line string }
	var items []reminderItem
	for _, habit := range habits {
		if !habit.DoneToday {
			line := truncateRunes(habit.Title, reminderTitleLimitRunes)
			if includeIDs {
				line = fmt.Sprintf("[habit %d] %s", habit.ID, line)
			}
			items = append(items, reminderItem{"🔁 Habits for today", line})
		}
	}
	for _, task := range tasks {
		marker := ""
		var details []string
		if task.Priority == "high" {
			details = append(details, "high")
		}
		switch {
		case task.Due == "":
		case task.Due < today:
			marker = "⚠️ "
			details = append(details, "overdue since "+task.Due)
		case task.Due == today:
			marker = "📅 "
			details = append(details, "due today")
		default:
			details = append(details, "due "+task.Due)
		}
		line := marker + truncateRunes(task.Title, reminderTitleLimitRunes)
		if len(details) > 0 {
			line += " (" + strings.Join(details, ", ") + ")"
		}
		if includeIDs {
			line = fmt.Sprintf("[task %d] %s", task.ID, line)
		}
		items = append(items, reminderItem{"📋 To-dos in " + task.Group, line})
	}

	var text strings.Builder
	currentSection := ""
	shown := 0
	for _, item := range items {
		addition := ""
		if item.section != currentSection {
			addition = "\n" + item.section + "\n"
		}
		addition += "  • " + item.line + "\n"
		if text.Len()+len(addition) > reminderTextLimitBytes {
			break
		}
		text.WriteString(addition)
		currentSection = item.section
		shown++
	}
	if hidden := len(items) - shown; hidden > 0 {
		fmt.Fprintf(&text, "\n+%d more", hidden)
	}
	return strings.TrimSpace(text.String())
}

// runAgent runs command with sh -c, writes input to its stdin and returns its stdout.
func runAgent(ctx context.Context, command, input string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, agentTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	cmd.Stdin = strings.NewReader(input)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("agent command: %v: %s", err, truncateRunes(strings.TrimSpace(stderr.String()), 500))
	}
	output := strings.TrimSpace(stdout.String())
	if output == "" {
		return "", fmt.Errorf("agent command: empty output")
	}
	return truncateRunes(output, agentOutputLimitRunes), nil
}

func (r *reminder) render(includeIDs bool) (string, error) {
	habits, err := r.store.ListHabits()
	if err != nil {
		return "", err
	}
	tasks, err := r.store.ListTasks("", false)
	if err != nil {
		return "", err
	}
	return buildReminder(habits, tasks, todayDate(), includeIDs), nil
}

// runSchedule sends the reminder at each interval and the nag in the 20-minute slots between them, both only in active hours.
func (r *reminder) runSchedule(ctx context.Context) {
	for {
		now := time.Now()
		next := nextReminderTime(now, r.intervalMinutes)
		nextNag := nextReminderTime(now, nagIntervalMinutes)
		// The reminder already lists the late tasks, so it wins a shared slot.
		isNag := nextNag.Before(next)
		if isNag {
			next = nextNag
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(next)):
		}
		if !withinActiveHours(next, r.activeStartHour, r.activeEndHour) {
			continue
		}
		sleeping, err := r.store.GetState(sleepingKey)
		if err != nil {
			log.Printf("reminder: %v", err)
		}
		if sleeping == "true" {
			continue
		}
		if isNag {
			err = r.nag(ctx, next)
		} else {
			_, err = r.send(ctx, true)
		}
		if err != nil {
			log.Printf("reminder: %v", err)
		}
	}
}

// buildNag lists the pending tasks that are overdue, or due today from nagDueTodayStartHour. Empty text means no task is late.
func buildNag(tasks []Task, today string, hour int) string {
	var lines []string
	for _, task := range tasks {
		switch {
		case task.Due != "" && task.Due < today:
			lines = append(lines, "  • ⚠️ "+truncateRunes(task.Title, reminderTitleLimitRunes)+" (overdue since "+task.Due+")")
		case task.Due == today && hour >= nagDueTodayStartHour:
			lines = append(lines, "  • 📅 "+truncateRunes(task.Title, reminderTitleLimitRunes)+" (due today)")
		}
	}
	if len(lines) == 0 {
		return ""
	}
	text := "⏰ Still not done:\n" + strings.Join(lines, "\n") + "\n\nMark it done or move the deadline to stop this message."
	return truncateRunes(text, reminderTextLimitBytes)
}

// nag sends the late tasks every 20 minutes until they are done or have a later deadline.
func (r *reminder) nag(ctx context.Context, moment time.Time) error {
	tasks, err := r.store.ListTasks("", false)
	if err != nil {
		return err
	}
	return r.replaceMessage(ctx, lastNagMessageKey, buildNag(tasks, moment.Format(dateLayout), moment.Hour()))
}

// send replaces the previous reminder, so the chat keeps only the current list. It reports false when nothing is pending.
// With writeWithAgent, the agent command writes the text; the plain list is the fallback when it fails.
func (r *reminder) send(ctx context.Context, writeWithAgent bool) (bool, error) {
	text, err := r.render(false)
	if err != nil {
		return false, err
	}
	if writeWithAgent && text != "" {
		input := fmt.Sprintf("%s\n\nNow: %s\n\nPending items:\n%s", r.agentPrompt, time.Now().Format("Monday 2006-01-02 15:04"), text)
		if agentText, err := runAgent(ctx, r.agentCommand, input); err != nil {
			log.Printf("reminder: %v", err)
		} else {
			text = agentText
		}
	}
	return text != "", r.replaceMessage(ctx, lastReminderMessageKey, text)
}

// replaceMessage deletes the message whose ID is stored at stateKey, then sends text and stores its ID. Empty text only deletes.
func (r *reminder) replaceMessage(ctx context.Context, stateKey, text string) error {
	previousMessageID, err := r.store.GetState(stateKey)
	if err != nil {
		return err
	}
	if previousMessageID != "" {
		messageID, _ := strconv.ParseInt(previousMessageID, 10, 64)
		// Telegram refuses to delete messages older than 48 hours; that is not a reason to skip this message.
		if err := r.bot.call(ctx, "deleteMessage", map[string]any{"chat_id": r.bot.chatID, "message_id": messageID}, nil); err != nil {
			log.Printf("reminder: %v", err)
		}
		if err := r.store.SetState(stateKey, ""); err != nil {
			return err
		}
	}
	if text == "" {
		return nil
	}
	var message telegramMessage
	if err := r.bot.call(ctx, "sendMessage", map[string]any{"chat_id": r.bot.chatID, "text": text}, &message); err != nil {
		return err
	}
	return r.store.SetState(stateKey, strconv.FormatInt(message.MessageID, 10))
}

func (r *reminder) pollUpdates(ctx context.Context) {
	if err := r.bot.call(ctx, "setMyCommands", map[string]any{"commands": telegramCommandMenu}, nil); err != nil {
		log.Printf("reminder: %v", err)
	}
	var nextUpdateOffset int64
	for ctx.Err() == nil {
		var updates []telegramUpdate
		err := r.bot.call(ctx, "getUpdates", map[string]any{
			"offset": nextUpdateOffset, "timeout": 50, "allowed_updates": []string{"message", "callback_query"},
		}, &updates)
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("reminder: %v", err)
				time.Sleep(5 * time.Second)
			}
			continue
		}
		for _, update := range updates {
			nextUpdateOffset = update.UpdateID + 1
			if update.Message != nil && update.Message.Chat.ID == r.bot.chatID {
				r.reply(ctx, r.handleTextMessage(ctx, update.Message.Text))
			}
			if query := update.CallbackQuery; query != nil && query.Message != nil && query.Message.Chat.ID == r.bot.chatID {
				r.handleConfirmationButton(ctx, query)
			}
		}
	}
}
