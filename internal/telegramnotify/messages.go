package telegramnotify

import (
	"strconv"
	"strings"
)

// maxResultQuoteLen caps the quoted client result inside the comment
// notification so the whole message stays well under Telegram's 4096-char limit.
const maxResultQuoteLen = 500

// WorkoutComment is what the "trainer commented on your result" message shows.
type WorkoutComment struct {
	ProgramName   string
	ProgramNameRu string
	WeekNumber    int
	DayNumber     int
	ResultText    string
	CommentText   string
}

// ProgramDisplayName prefers the Russian program name.
func ProgramDisplayName(name, nameRu string) string {
	if strings.TrimSpace(nameRu) != "" {
		return strings.TrimSpace(nameRu)
	}
	return strings.TrimSpace(name)
}

// AssignedMessage tells a client that a program was assigned.
func AssignedMessage(trainerName, programName string) string {
	return "Тренер " + trainerName + " назначил вам программу «" + programName + "».\n\nОткройте «Программа» в меню."
}

// SyncedMessage tells a client that their program was updated.
func SyncedMessage(trainerName, programName string) string {
	return "Тренер " + trainerName + " обновил вашу программу «" + programName + "».\n\nОткройте «Программа» в меню, чтобы посмотреть изменения."
}

// WorkoutCommentMessage quotes the client's result and the trainer's reply.
func WorkoutCommentMessage(trainerName string, c WorkoutComment) string {
	programName := ProgramDisplayName(c.ProgramName, c.ProgramNameRu)
	if programName == "" {
		programName = "программа"
	}
	return "Тренер " + trainerName + " ответил на ваш результат тренировки «" + programName +
		"», неделя " + strconv.Itoa(c.WeekNumber) + ", день " + strconv.Itoa(c.DayNumber) + ".\n\n" +
		"Ваш результат:\n" + truncateRunes(strings.TrimSpace(c.ResultText), maxResultQuoteLen) + "\n\n" +
		"Ответ тренера:\n" + c.CommentText
}

func truncateRunes(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return strings.TrimSpace(string(runes[:max])) + "…"
}
