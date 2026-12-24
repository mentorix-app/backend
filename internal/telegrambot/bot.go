package telegrambot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/google/uuid"

	"mentorix-backend/internal/leaderboard"
	"mentorix-backend/internal/program"
	"mentorix-backend/internal/telegram"
	"mentorix-backend/internal/trainerclient"
	"mentorix-backend/internal/workoutcompletion"
)

const (
	inviteStartPrefix = "inv_"
	// linkStartArg is the /start argument the app's deep link carries to request a link code.
	linkStartArg = "link"
)

type trainerClient interface {
	AcceptInvite(ctx context.Context, req trainerclient.AcceptInviteRequest) (trainerclient.AcceptInviteResult, error)
	RefreshTelegramAvatar(ctx context.Context, telegramUserID string) error
	ListTelegramTrainers(ctx context.Context, telegramUserID string) (trainerclient.TelegramTrainerList, error)
	SetTelegramActiveTrainer(ctx context.Context, telegramUserID string, trainerID uuid.UUID) (*trainerclient.ActiveTrainerResponse, error)
	GetTelegramProgram(ctx context.Context, telegramUserID string, trainerID *uuid.UUID) (trainerclient.TelegramProgramResponse, error)
	ClientUserIDByTelegram(ctx context.Context, telegramUserID string) (uuid.UUID, error)
	GetTelegramActiveTrainer(ctx context.Context, telegramUserID string) (*trainerclient.ActiveTrainerResponse, error)
}

type telegramAPI interface {
	Send(c tgbotapi.Chattable) (tgbotapi.Message, error)
	Request(c tgbotapi.Chattable) (*tgbotapi.APIResponse, error)
}

// ClientAnalyticsLinker issues signed links to the client analytics page.
// Implemented by analytics.ClientLinkBuilder; nil means the feature is off.
type ClientAnalyticsLinker interface {
	BuildClientAnalyticsLink(clientUserID, trainerID uuid.UUID) string
}

// LeaderboardReader gives the leaderboards of a client's program from one trainer, keyed
// by block_key; only those the client takes part in. Implemented by leaderboard.Store.
type LeaderboardReader interface {
	ClientBlocks(ctx context.Context, clientUserID, trainerID uuid.UUID) (map[uuid.UUID]leaderboard.BlockRef, error)
}

// LinkCodeIssuer hands out one-time codes that link a Telegram user to an app
// account. Implemented by auth.LinkCodeStore; nil disables `/start link`.
type LinkCodeIssuer interface {
	Issue(ctx context.Context, telegramUserID string) (string, error)
}

type Bot struct {
	api       telegramAPI
	clients   trainerClient
	workouts  *workoutcompletion.Service
	pending   workoutcompletion.PendingStore
	links     ClientAnalyticsLinker
	avatars   trainerclient.AvatarCheckStore
	linkCodes LinkCodeIssuer
	boards    LeaderboardReader
	linkBase  string // of the app links, empty for no button
	menu      tgbotapi.ReplyKeyboardMarkup
}

type BotOption func(*Bot)

func WithWorkoutCompletions(svc *workoutcompletion.Service, pending workoutcompletion.PendingStore) BotOption {
	return func(b *Bot) {
		b.workouts = svc
		b.pending = pending
	}
}

// WithAvatarCheckStore limits the avatar refresh to once per store window per
// user; without it the avatar is refreshed on every message.
func WithAvatarCheckStore(s trainerclient.AvatarCheckStore) BotOption {
	return func(b *Bot) {
		b.avatars = s
	}
}

// WithLinkCodes enables `/start link`, which answers with a code the client
// types into the app. Without it `/start link` behaves like a bare `/start`.
func WithLinkCodes(i LinkCodeIssuer) BotOption {
	return func(b *Bot) {
		b.linkCodes = i
	}
}

// WithClientAnalyticsLink enables the «Статистика» button.
func WithClientAnalyticsLink(l ClientAnalyticsLinker) BotOption {
	return func(b *Bot) {
		b.links = l
	}
}

// WithLeaderboards names the leaderboards of a day in the day message.
func WithLeaderboards(r LeaderboardReader) BotOption {
	return func(b *Bot) {
		b.boards = r
	}
}

// WithAppLinkBase adds buttons that open those leaderboards in the app. An empty base
// leaves them out.
func WithAppLinkBase(base string) BotOption {
	return func(b *Bot) {
		b.linkBase = base
	}
}

func New(api telegramAPI, clients trainerClient, opts ...BotOption) *Bot {
	b := &Bot{api: api, clients: clients}
	for _, opt := range opts {
		opt(b)
	}
	b.menu = mainMenuKeyboard(b.links != nil)
	return b
}

func NewFromToken(token string, clients trainerClient, opts ...BotOption) *Bot {
	return New(telegram.NewBotAPI(token), clients, opts...)
}

func (b *Bot) HandleUpdate(ctx context.Context, update tgbotapi.Update) {
	if update.CallbackQuery != nil {
		b.handleCallbackQuery(ctx, update.CallbackQuery)
		return
	}
	if update.Message == nil {
		return
	}
	b.handleMessage(ctx, update.Message)
}

func (b *Bot) handleMessage(ctx context.Context, msg *tgbotapi.Message) {
	tgID := telegramUserID(msg.From)
	if tgID != "" && b.avatarCheckDue(ctx, tgID) {
		_ = b.clients.RefreshTelegramAvatar(ctx, tgID)
	}

	if msg.IsCommand() {
		b.clearWorkoutPending(ctx, tgID)
		switch msg.Command() {
		case "start":
			b.handleStart(ctx, msg)
			return
		case "menu", "help":
			b.sendText(msg.Chat.ID, helpText(b.links != nil), b.menu)
			return
		}
	}

	switch strings.TrimSpace(msg.Text) {
	case btnProgram, btnTrainers, btnHelp, btnStats:
		b.clearWorkoutPending(ctx, tgID)
	}

	if b.tryHandleWorkoutResult(ctx, msg) {
		return
	}

	switch strings.TrimSpace(msg.Text) {
	case btnProgram:
		b.handleProgram(ctx, msg.Chat.ID, tgID)
		return
	case btnTrainers:
		b.handleTrainers(ctx, msg.Chat.ID, tgID)
		return
	case btnStats:
		b.handleStats(ctx, msg.Chat.ID, tgID)
		return
	case btnHelp:
		b.sendText(msg.Chat.ID, helpText(b.links != nil), b.menu)
		return
	default:
		if strings.TrimSpace(msg.Text) != "" {
			b.sendText(msg.Chat.ID, "Выберите пункт меню или отправьте /menu.", b.menu)
		}
	}
}

// avatarCheckDue is false when the avatar was checked recently or the check
// state is unavailable (Redis error): the refresh is optional, the update is not.
func (b *Bot) avatarCheckDue(ctx context.Context, tgID string) bool {
	if b.avatars == nil {
		return true
	}
	due, err := b.avatars.Claim(ctx, tgID)
	return err == nil && due
}

func (b *Bot) handleStart(ctx context.Context, msg *tgbotapi.Message) {
	if token, ok := parseInviteToken(msg.CommandArguments()); ok {
		b.acceptInvite(ctx, msg, token)
		return
	}
	if b.linkCodes != nil && strings.TrimSpace(msg.CommandArguments()) == linkStartArg {
		b.sendLinkCode(ctx, msg)
		return
	}
	b.sendText(msg.Chat.ID, "Откройте ссылку-приглашение от тренера или выберите пункт меню.", b.menu)
}

// sendLinkCode answers `/start link`. The text states the lifetime of
// auth.LinkCodeTTL (10 minutes) and avoids Markdown specials besides the code span.
func (b *Bot) sendLinkCode(ctx context.Context, msg *tgbotapi.Message) {
	if msg.Chat == nil {
		return
	}
	// A code goes only to a human in a private chat: in a group anyone could read it.
	tgID := telegramUserID(msg.From)
	if !msg.Chat.IsPrivate() || msg.From == nil || msg.From.IsBot || tgID == "" || tgID == "0" {
		b.sendText(msg.Chat.ID, "Чтобы получить код, напишите боту в личные сообщения.", b.menu)
		return
	}
	code, err := b.linkCodes.Issue(ctx, tgID)
	if err != nil {
		slog.ErrorContext(ctx, "issue telegram link code", "error", err)
		b.sendText(msg.Chat.ID, "Не удалось создать код. Попробуйте позже.", b.menu)
		return
	}
	b.sendMarkdown(msg.Chat.ID, linkCodeText(code), b.menu)
}

func linkCodeText(code string) string {
	return "Ваш код для привязки Telegram:\n\n" +
		"`" + code + "`\n\n" +
		"Код действует 10 минут. Введите его в приложении Mentorix, в разделе привязки Telegram.\n\n" +
		"Не передавайте код никому."
}

func (b *Bot) handleProgram(ctx context.Context, chatID int64, telegramUserID string) {
	resp, err := b.clients.GetTelegramProgram(ctx, telegramUserID, nil)
	if err != nil {
		b.sendText(chatID, menuErrorText(err), b.menu)
		return
	}
	if !resp.HasProgram || resp.Program == nil {
		b.sendText(chatID, formatProgramSummary(resp), b.menu)
		return
	}
	var completed map[uuid.UUID]struct{}
	if b.workouts != nil && resp.Assignment != nil {
		var cerr error
		completed, cerr = b.workouts.CompletedDayKeys(ctx, resp.Assignment.CompletionCycleID)
		if cerr != nil {
			b.sendText(chatID, menuErrorText(cerr), b.menu)
			return
		}
	}
	inline := programWeeksKeyboard(resp.Program.Weeks, completed)
	if len(inline.InlineKeyboard) == 0 {
		b.sendText(chatID, formatProgramEmptyTrainingDays(resp.TrainerDisplayName), b.menu)
		return
	}
	b.sendMarkdownWithInline(chatID, formatProgramSummary(resp), b.menu, inline)
}

func (b *Bot) handleProgramWeek(ctx context.Context, chatID int64, telegramUserID string, weekNumber int) {
	resp, err := b.clients.GetTelegramProgram(ctx, telegramUserID, nil)
	if err != nil {
		b.sendText(chatID, menuErrorText(err), b.menu)
		return
	}
	if !resp.HasProgram || resp.Program == nil {
		b.sendText(chatID, formatProgramNotFoundMessage(), b.menu)
		return
	}
	week, ok := findWeek(resp.Program.Weeks, weekNumber)
	if !ok || !weekHasSelectableDays(*week) {
		b.sendText(chatID, formatProgramNotFoundMessage(), b.menu)
		return
	}
	var completed map[uuid.UUID]struct{}
	if b.workouts != nil && resp.Assignment != nil {
		var cerr error
		completed, cerr = b.workouts.CompletedDayKeys(ctx, resp.Assignment.CompletionCycleID)
		if cerr != nil {
			b.sendText(chatID, menuErrorText(cerr), b.menu)
			return
		}
	}
	inline := programDaysKeyboard(weekNumber, week.Days, completed)
	if len(inline.InlineKeyboard) == 0 {
		b.sendText(chatID, formatProgramNotFoundMessage(), b.menu)
		return
	}
	b.sendMarkdownWithInline(chatID, formatProgramWeekPicker(weekNumber), b.menu, inline)
}

func (b *Bot) handleProgramDay(ctx context.Context, chatID int64, telegramUserID string, weekNumber, dayNumber int) {
	resp, err := b.clients.GetTelegramProgram(ctx, telegramUserID, nil)
	if err != nil {
		b.sendText(chatID, menuErrorText(err), b.menu)
		return
	}
	if !resp.HasProgram || resp.Program == nil {
		b.sendText(chatID, formatProgramNotFoundMessage(), b.menu)
		return
	}
	week, ok := findWeek(resp.Program.Weeks, weekNumber)
	if !ok {
		b.sendText(chatID, formatProgramNotFoundMessage(), b.menu)
		return
	}
	day, ok := findDay(week.Days, dayNumber)
	if !ok || !dayIsVisible(*day) {
		b.sendText(chatID, formatProgramNotFoundMessage(), b.menu)
		return
	}
	completed := false
	if dayHasExercises(*day) && b.workouts != nil && resp.Assignment != nil {
		completed, err = b.workouts.IsCompleted(ctx, resp.Assignment.CompletionCycleID, day.DayKey)
		if err != nil {
			b.sendText(chatID, menuErrorText(err), b.menu)
			return
		}
	}
	boards := b.dayLeaderboards(ctx, telegramUserID, resp.TrainerID, *day)
	b.sendProgramDay(chatID, weekNumber, dayNumber, *day, resp.Program.Weeks, completed, boards)
}

func (b *Bot) sendProgramDay(
	chatID int64, weekNumber, dayNumber int, day program.Day, weeks []program.Week, completed bool,
	boards map[uuid.UUID]leaderboard.BlockRef,
) {
	inline := programDayKeyboard(weeks, weekNumber, dayNumber, day, completed)
	var arena [][]tgbotapi.InlineKeyboardButton
	if b.linkBase != "" {
		arena = arenaRows(b.linkBase, day, boards)
	}
	messages := splitMessages(formatProgramDayParts(weekNumber, dayNumber, day, boards), messageLimit)
	last := len(messages) - 1
	for _, text := range messages[:last] {
		b.sendMarkdown(chatID, text, b.menu)
	}
	b.sendDayKeyboard(chatID, messages[last], arena, inline)
}

// sendDayKeyboard sends the last part of the day message with the Arena buttons above the
// others. When Telegram refuses it (400), so nothing arrived, it goes once without them:
// an address it does not take must not cost the other buttons.
func (b *Bot) sendDayKeyboard(
	chatID int64, text string, arena [][]tgbotapi.InlineKeyboardButton, inline tgbotapi.InlineKeyboardMarkup,
) {
	if len(arena) > 0 {
		msg := tgbotapi.NewMessage(chatID, text)
		msg.ParseMode = tgbotapi.ModeMarkdown
		msg.ReplyMarkup = tgbotapi.NewInlineKeyboardMarkup(append(arena, inline.InlineKeyboard...)...)
		_, err := b.api.Send(msg)
		if err == nil {
			return
		}
		var apiErr *tgbotapi.Error
		if !errors.As(err, &apiErr) || apiErr.Code != http.StatusBadRequest {
			slog.Error("send telegram day message", "chat_id", chatID, "error", telegram.StripURL(err))
			b.sendText(chatID, text, b.menu)
			return
		}
		slog.Warn("telegram refused the arena buttons, sending without them",
			"chat_id", chatID, "error", telegram.StripURL(err))
	}
	b.sendMarkdownWithInline(chatID, text, b.menu, inline)
}

func (b *Bot) handleTrainers(ctx context.Context, chatID int64, telegramUserID string) {
	list, err := b.clients.ListTelegramTrainers(ctx, telegramUserID)
	if err != nil {
		b.sendText(chatID, menuErrorText(err), b.menu)
		return
	}
	text, trainers := formatTrainers(list)
	inline := trainersInlineKeyboard(trainers)
	if len(inline.InlineKeyboard) == 0 {
		b.sendMarkdown(chatID, text, b.menu)
		return
	}
	b.sendMarkdownWithInline(chatID, text, b.menu, inline)
}

// handleStats sends a signed link to the client's analytics page for the
// active trainer. The link itself sits in an inline URL button so it does not
// show up as text in the chat history.
func (b *Bot) handleStats(ctx context.Context, chatID int64, telegramUserID string) {
	if b.links == nil {
		b.sendText(chatID, formatStatsUnavailable(), b.menu)
		return
	}
	clientUserID, err := b.clients.ClientUserIDByTelegram(ctx, telegramUserID)
	if err != nil {
		b.sendText(chatID, menuErrorText(err), b.menu)
		return
	}
	trainer, err := b.clients.GetTelegramActiveTrainer(ctx, telegramUserID)
	if err != nil {
		b.sendText(chatID, menuErrorText(err), b.menu)
		return
	}
	link := b.links.BuildClientAnalyticsLink(clientUserID, trainer.TrainerID)
	if link == "" {
		b.sendText(chatID, formatStatsUnavailable(), b.menu)
		return
	}
	inline := tgbotapi.NewInlineKeyboardMarkup(tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonURL("Открыть статистику", link),
	))
	b.sendTextWithInline(chatID, formatStatsMessage(trainer.DisplayName), formatStatsUnavailable(), b.menu, inline)
}

func (b *Bot) handleCallbackQuery(ctx context.Context, query *tgbotapi.CallbackQuery) {
	if query == nil || query.Message == nil {
		return
	}

	tgID := telegramUserID(query.From)
	chatID := query.Message.Chat.ID

	if query.Data == programDayDoneCancelCallbackData {
		b.answerCallback(query.ID, "")
		b.handlePendingCancel(ctx, chatID, tgID)
		return
	}

	// Any other button clears pending wait for result text.
	if weekNum, dayNum, ok := parseProgramDayDoneCallback(query.Data); ok {
		b.handleProgramDayDone(ctx, chatID, tgID, weekNum, dayNum, query.ID)
		return
	}

	b.clearWorkoutPending(ctx, tgID)
	_, _ = b.api.Request(tgbotapi.NewCallback(query.ID, ""))

	if trainerID, ok := parseTrainerCallback(query.Data); ok {
		b.handleTrainerCallback(ctx, chatID, tgID, trainerID)
		return
	}
	if weekNum, ok := parseProgramWeekCallback(query.Data); ok {
		b.handleProgramWeek(ctx, chatID, tgID, weekNum)
		return
	}
	if weekNum, dayNum, ok := parseProgramDayCallback(query.Data); ok {
		b.handleProgramDay(ctx, chatID, tgID, weekNum, dayNum)
	}
}

func (b *Bot) handleTrainerCallback(ctx context.Context, chatID int64, tgID string, trainerID uuid.UUID) {
	_, err := b.clients.SetTelegramActiveTrainer(ctx, tgID, trainerID)
	if err != nil {
		b.sendText(chatID, menuErrorText(err), b.menu)
		return
	}
	list, err := b.clients.ListTelegramTrainers(ctx, tgID)
	if err != nil {
		b.sendText(chatID, menuErrorText(err), b.menu)
		return
	}
	for _, t := range list.Items {
		if t.TrainerID == trainerID {
			b.sendMarkdown(chatID, formatActiveTrainerNotification(t), b.menu)
			return
		}
	}
	b.sendText(chatID, formatProgramNotFoundMessage(), b.menu)
}

func (b *Bot) acceptInvite(ctx context.Context, msg *tgbotapi.Message, token string) {
	result, err := b.clients.AcceptInvite(ctx, trainerclient.AcceptInviteRequest{
		Token:          token,
		TelegramUserID: telegramUserID(msg.From),
		DisplayName:    displayName(msg.From),
	})
	if err != nil {
		b.sendText(msg.Chat.ID, inviteErrorText(err), b.menu)
		return
	}

	text := welcomeMessage(result)
	list, _ := b.clients.ListTelegramTrainers(ctx, telegramUserID(msg.From))
	if len(list.Items) > 1 && !result.AlreadyLinked {
		text += "\n\nСменить активного тренера можно в «Тренеры»."
	}
	b.sendText(msg.Chat.ID, text, b.menu)
}

func welcomeMessage(result trainerclient.AcceptInviteResult) string {
	if result.AlreadyLinked {
		return fmt.Sprintf("Вы уже подключены к тренеру %s.", result.TrainerDisplayName)
	}
	return fmt.Sprintf("Вы подключены к тренеру %s.\n\nТренер скоро назначит программу — мы пришлём уведомление.", result.TrainerDisplayName)
}

func (b *Bot) sendText(chatID int64, text string, keyboard tgbotapi.ReplyKeyboardMarkup) {
	msg := tgbotapi.NewMessage(chatID, text)
	msg.ReplyMarkup = keyboard
	if _, err := b.api.Send(msg); err != nil {
		slog.Error("send telegram message", "chat_id", chatID, "error", err)
	}
}

func (b *Bot) sendMarkdown(chatID int64, text string, keyboard tgbotapi.ReplyKeyboardMarkup) {
	msg := tgbotapi.NewMessage(chatID, text)
	msg.ParseMode = tgbotapi.ModeMarkdown
	msg.ReplyMarkup = keyboard
	if _, err := b.api.Send(msg); err != nil {
		b.sendText(chatID, text, keyboard)
	}
}

func (b *Bot) sendMarkdownWithInline(chatID int64, text string, keyboard tgbotapi.ReplyKeyboardMarkup, inline tgbotapi.InlineKeyboardMarkup) {
	msg := tgbotapi.NewMessage(chatID, text)
	msg.ParseMode = tgbotapi.ModeMarkdown
	msg.ReplyMarkup = inline
	if _, err := b.api.Send(msg); err != nil {
		b.sendText(chatID, text, keyboard)
		return
	}
}

// sendTextWithInline sends plain text with an inline keyboard; if Telegram
// rejects the message, fallbackText is sent with the reply menu instead.
func (b *Bot) sendTextWithInline(chatID int64, text, fallbackText string, keyboard tgbotapi.ReplyKeyboardMarkup, inline tgbotapi.InlineKeyboardMarkup) {
	msg := tgbotapi.NewMessage(chatID, text)
	msg.ReplyMarkup = inline
	if _, err := b.api.Send(msg); err != nil {
		b.sendText(chatID, fallbackText, keyboard)
	}
}

func parseInviteToken(arg string) (string, bool) {
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return "", false
	}
	if !strings.HasPrefix(arg, inviteStartPrefix) {
		return "", false
	}
	token := strings.TrimPrefix(arg, inviteStartPrefix)
	if token == "" {
		return "", false
	}
	return token, true
}

func telegramUserID(user *tgbotapi.User) string {
	if user == nil {
		return ""
	}
	return strconv.FormatInt(user.ID, 10)
}

func displayName(user *tgbotapi.User) string {
	if user == nil {
		return "Client"
	}
	parts := make([]string, 0, 2)
	if n := strings.TrimSpace(user.FirstName); n != "" {
		parts = append(parts, n)
	}
	if n := strings.TrimSpace(user.LastName); n != "" {
		parts = append(parts, n)
	}
	if len(parts) == 0 {
		return "Client"
	}
	return strings.Join(parts, " ")
}

func inviteErrorText(err error) string {
	switch {
	case errors.Is(err, trainerclient.ErrInviteNotFound):
		return "Ссылка не найдена. Попросите новую у тренера."
	case errors.Is(err, trainerclient.ErrInviteExpired):
		return "Ссылка устарела. Попросите новую у тренера."
	case errors.Is(err, trainerclient.ErrInviteConsumed):
		return "Ссылка уже использована. Попросите новую у тренера."
	case errors.Is(err, program.ErrClientBlocked):
		return "Тренер ограничил доступ. Свяжитесь с тренером."
	case errors.Is(err, trainerclient.ErrClientLimitReached):
		return "У тренера сейчас нет свободных мест. Сообщите тренеру — он освободит место или расширит тариф."
	case errors.Is(err, trainerclient.ErrSelfInvite):
		return "Это ваша собственная ссылка-приглашение: подключиться к самому себе нельзя."
	case errors.Is(err, trainerclient.ErrInviteNotConfigured):
		return "Бот временно недоступен. Попробуйте позже."
	}
	return "Не удалось принять приглашение. Попробуйте позже."
}

func helpText(withStats bool) string {
	text := "Mentorix — программы тренировок от вашего тренера.\n\n" +
		"📅 Программа — выбор недели и дня\n" +
		"👤 Тренеры — ваши тренеры\n"
	if withStats {
		text += "📊 Статистика — ссылка на страницу с вашей статистикой\n"
	}
	return text + "\nКоманды: /menu — показать меню"
}
