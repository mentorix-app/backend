package telegrambot

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/google/uuid"

	"mentorix-backend/internal/leaderboard"
	"mentorix-backend/internal/program"
	"mentorix-backend/internal/telegramnotify"
)

const (
	leaderboardIcon = "🏆 "
	btnOpenArena    = "Открыть Арену в приложении"
	// maxButtonTitleRunes keeps the label of a button with a title short.
	maxButtonTitleRunes = 60
)

// dayLeaderboards returns the leaderboards of the day's blocks, keyed by block_key. They
// are kept beside the day, never in it: the day is also what a completion snapshots. A
// failed read is logged and leaves them out; the day message goes without them.
func (b *Bot) dayLeaderboards(
	ctx context.Context, telegramUserID string, trainerID uuid.UUID, day program.Day,
) map[uuid.UUID]leaderboard.BlockRef {
	if b.boards == nil || len(day.Blocks) == 0 {
		return nil
	}
	clientUserID, err := b.clients.ClientUserIDByTelegram(ctx, telegramUserID)
	if err != nil {
		slog.ErrorContext(ctx, "read leaderboards of a day: client", "error", err)
		return nil
	}
	boards, err := b.boards.ClientBlocks(ctx, clientUserID, trainerID)
	if err != nil {
		slog.ErrorContext(ctx, "read leaderboards of a day", "error", err)
		return nil
	}
	return boards
}

// leaderboardTitle is a title on one line.
func leaderboardTitle(title string) string { return strings.Join(strings.Fields(title), " ") }

// arenaRows is one button per leaderboard of the day, in block order. With several, each
// label starts with its title, so that it shows when Telegram cuts the label, and a
// repeated title is numbered.
func arenaRows(linkBase string, day program.Day, boards map[uuid.UUID]leaderboard.BlockRef) [][]tgbotapi.InlineKeyboardButton {
	var found []leaderboard.BlockRef
	for _, block := range day.Blocks {
		if board, ok := boards[block.BlockKey]; ok {
			found = append(found, board)
		}
	}
	seen := map[string]int{}
	rows := make([][]tgbotapi.InlineKeyboardButton, 0, len(found))
	for _, board := range found {
		label := btnOpenArena
		if len(found) > 1 {
			title := leaderboardTitle(board.Title)
			if runes := []rune(title); len(runes) > maxButtonTitleRunes {
				title = string(runes[:maxButtonTitleRunes]) + "…"
			}
			seen[title]++
			if n := seen[title]; n > 1 {
				title = fmt.Sprintf("%s (%d)", title, n)
			}
			label = leaderboardIcon + title + " · " + btnOpenArena
		}
		rows = append(rows, tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonURL(label, telegramnotify.ArenaURL(linkBase, board.LeaderboardID)),
		))
	}
	return rows
}
