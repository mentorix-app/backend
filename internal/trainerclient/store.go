package trainerclient

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"mentorix-backend/internal/auth"
	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
	"mentorix-backend/internal/displayname"
	"mentorix-backend/internal/program"
	"mentorix-backend/internal/subscription"
)

// inviteTokenPrefix starts the Telegram deep-link payload: start=inv_<token>.
const inviteTokenPrefix = "inv_"

const pgCheckViolationCode = "23514"

type Store struct {
	pool *pgxpool.Pool
	q    *sqlc.Queries
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool, q: sqlc.New(pool)}
}

func (s *Store) TrainerIDForUser(ctx context.Context, trainerUserID uuid.UUID) (uuid.UUID, error) {
	id, err := s.q.GetTrainerIDByUserID(ctx, pgconv.ToPGUUID(trainerUserID))
	if err != nil {
		return uuid.Nil, err
	}
	return pgconv.FromPGUUID(id), nil
}

func (s *Store) CreateInvite(ctx context.Context, trainerID uuid.UUID, ttl time.Duration) (sqlc.MentorixTrainerInvite, string, error) {
	token, err := newInviteToken()
	if err != nil {
		return sqlc.MentorixTrainerInvite{}, "", err
	}
	now := time.Now().UTC()
	if _, err := s.q.DeleteStaleTrainerInvitesByTrainerID(ctx, pgconv.ToPGUUID(trainerID)); err != nil {
		return sqlc.MentorixTrainerInvite{}, "", fmt.Errorf("delete stale trainer invites: %w", err)
	}
	row, err := s.q.InsertTrainerInvite(ctx, sqlc.InsertTrainerInviteParams{
		TrainerID: pgconv.ToPGUUID(trainerID),
		Token:     token,
		ExpiresAt: now.Add(ttl),
	})
	if err != nil {
		return sqlc.MentorixTrainerInvite{}, "", fmt.Errorf("insert trainer invite: %w", err)
	}
	return row, token, nil
}

func (s *Store) ListClients(ctx context.Context, trainerID uuid.UUID, params ListParams) (ClientListResult, error) {
	qPattern := qPattern(params.Query)
	total, err := s.q.CountTrainerClients(ctx, sqlc.CountTrainerClientsParams{
		TrainerID: pgconv.ToPGUUID(trainerID),
		QPattern:  qPattern,
	})
	if err != nil {
		return ClientListResult{}, fmt.Errorf("count trainer clients: %w", err)
	}

	rows, err := s.q.ListTrainerClients(ctx, sqlc.ListTrainerClientsParams{
		TrainerID: pgconv.ToPGUUID(trainerID),
		QPattern:  qPattern,
		SortBy:    params.SortBy,
		SortOrder: params.SortOrder,
		Limit:     int32(params.Limit),
		Offset:    int32(params.Offset()),
	})
	if err != nil {
		return ClientListResult{}, fmt.Errorf("list trainer clients: %w", err)
	}
	return clientListResult(mapTrainerClientRows(rows), params, int(total)), nil
}

func (s *Store) ListAllClients(ctx context.Context, params ListParams, preferTrainerID *uuid.UUID) (ClientListResult, error) {
	qPattern := qPattern(params.Query)
	total, err := s.q.CountAllTrainerClients(ctx, qPattern)
	if err != nil {
		return ClientListResult{}, fmt.Errorf("count all trainer clients: %w", err)
	}

	var prefer pgtype.UUID
	if preferTrainerID != nil {
		prefer = pgconv.ToPGUUID(*preferTrainerID)
	}

	rows, err := s.q.ListAllTrainerClients(ctx, sqlc.ListAllTrainerClientsParams{
		PreferTrainerID: prefer,
		QPattern:        qPattern,
		SortBy:          params.SortBy,
		SortOrder:       params.SortOrder,
		Limit:           int32(params.Limit),
		Offset:          int32(params.Offset()),
	})
	if err != nil {
		return ClientListResult{}, fmt.Errorf("list all trainer clients: %w", err)
	}
	return clientListResult(mapAllTrainerClientRows(rows), params, int(total)), nil
}

func mapTrainerClientRows(rows []sqlc.ListTrainerClientsRow) []clientListRow {
	out := make([]clientListRow, len(rows))
	for i, row := range rows {
		out[i] = clientListRow{
			clientUserID:       row.ClientUserID,
			trainerUserID:      row.TrainerUserID,
			trainerDisplayName: row.TrainerDisplayName,
			status:             row.Status,
			linkedAt:           row.CreatedAt,
			lastActiveAt:       timePtrFromAny(row.LastActiveAt),
			displayName:        row.DisplayName,
			avatarFilePath:     row.AvatarFilePath,
			avatarEtag:         row.AvatarEtag,
			assignmentID:       row.AssignmentID,
			programID:          row.ProgramID,
			programVersion:     row.ProgramVersionID,
			assignedAt:         row.AssignedAt,
			programName:        stringFromPtr(row.ProgramName),
			programNameRu:      stringFromPtr(row.ProgramNameRu),
			isBehindLatest:     row.IsBehindLatest,
		}
	}
	return out
}

func mapAllTrainerClientRows(rows []sqlc.ListAllTrainerClientsRow) []clientListRow {
	out := make([]clientListRow, len(rows))
	for i, row := range rows {
		out[i] = clientListRow{
			clientUserID:       row.ClientUserID,
			trainerUserID:      row.TrainerUserID,
			trainerDisplayName: row.TrainerDisplayName,
			status:             row.Status,
			linkedAt:           row.CreatedAt,
			lastActiveAt:       timePtrFromAny(row.LastActiveAt),
			displayName:        row.DisplayName,
			avatarFilePath:     row.AvatarFilePath,
			avatarEtag:         row.AvatarEtag,
			assignmentID:       row.AssignmentID,
			programID:          row.ProgramID,
			programVersion:     row.ProgramVersionID,
			assignedAt:         row.AssignedAt,
			programName:        stringFromPtr(row.ProgramName),
			programNameRu:      stringFromPtr(row.ProgramNameRu),
			isBehindLatest:     row.IsBehindLatest,
		}
	}
	return out
}

type clientListRow struct {
	clientUserID       pgtype.UUID
	trainerUserID      pgtype.UUID
	trainerDisplayName string
	status             string
	linkedAt           time.Time
	lastActiveAt       *time.Time
	displayName        string
	avatarFilePath     string
	avatarEtag         string
	assignmentID       pgtype.UUID
	programID          pgtype.UUID
	programVersion     pgtype.UUID
	assignedAt         pgtype.Timestamptz
	programName        string
	programNameRu      string
	isBehindLatest     bool
}

func clientListResult(rows []clientListRow, params ListParams, total int) ClientListResult {
	out := make([]Client, 0, len(rows))
	for _, row := range rows {
		client := Client{
			ClientUserID:       pgconv.FromPGUUID(row.clientUserID),
			TrainerUserID:      pgconv.FromPGUUID(row.trainerUserID),
			TrainerDisplayName: row.trainerDisplayName,
			DisplayName:        row.displayName,
			Status:             row.status,
			LinkedAt:           row.linkedAt.UTC(),
			LastActiveAt:       utcTimePtr(row.lastActiveAt),
			avatarFilePath:     row.avatarFilePath,
			avatarEtag:         row.avatarEtag,
		}
		if row.assignmentID.Valid {
			summary := &ClientProgramSummary{
				AssignmentID:     pgconv.FromPGUUID(row.assignmentID),
				ProgramID:        pgconv.FromPGUUID(row.programID),
				ProgramVersionID: pgconv.FromPGUUID(row.programVersion),
				AssignedAt:       row.assignedAt.Time.UTC(),
				ProgramName:      row.programName,
				ProgramNameRu:    row.programNameRu,
			}
			behind := row.isBehindLatest
			summary.IsBehindLatest = &behind
			client.ProgramAssignment = summary
		}
		out = append(out, client)
	}
	return ClientListResult{
		Items:      out,
		Pagination: paginationMeta(params.Page, params.Limit, total),
	}
}

func timePtrFromAny(v any) *time.Time {
	switch t := v.(type) {
	case time.Time:
		if t.IsZero() {
			return nil
		}
		u := t.UTC()
		return &u
	case *time.Time:
		return utcTimePtr(t)
	case pgtype.Timestamptz:
		if !t.Valid {
			return nil
		}
		u := t.Time.UTC()
		return &u
	default:
		return nil
	}
}

func utcTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// ListClientTrainers returns the trainers the client has an active link with,
// newest link first. The slice is never nil. A user without links, or one that
// does not exist, gets an empty slice.
func (s *Store) ListClientTrainers(ctx context.Context, clientUserID uuid.UUID) ([]ClientTrainer, error) {
	rows, err := s.q.ListActiveTrainersByClient(ctx, pgconv.ToPGUUID(clientUserID))
	if err != nil {
		return nil, fmt.Errorf("list client trainers: %w", err)
	}
	out := make([]ClientTrainer, 0, len(rows))
	for _, row := range rows {
		out = append(out, ClientTrainer{
			TrainerID:          pgconv.FromPGUUID(row.TrainerID),
			TrainerDisplayName: row.TrainerDisplayName,
			LinkedAt:           row.CreatedAt.UTC(),
			SharesHealth:       row.SharesHealth,
			trainerUserID:      pgconv.FromPGUUID(row.TrainerUserID),
			avatarFilePath:     row.AvatarFilePath,
			avatarEtag:         row.AvatarEtag,
		})
	}
	return out, nil
}

// SetSharesHealth sets shares_health of an active link and moves sharing_modified_at only when the
// value changes. A missing link is program.ErrClientNotLinked, a blocked one program.ErrClientBlocked.
func (s *Store) SetSharesHealth(ctx context.Context, clientUserID, trainerID uuid.UUID, shares bool) error {
	_, err := s.q.SetTrainerClientSharesHealth(ctx, sqlc.SetTrainerClientSharesHealthParams{
		SharesHealth: shares,
		TrainerID:    pgconv.ToPGUUID(trainerID),
		ClientUserID: pgconv.ToPGUUID(clientUserID),
	})
	if err == nil {
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("set shares health: %w", err)
	}
	link, err := s.q.GetTrainerClient(ctx, sqlc.GetTrainerClientParams{
		TrainerID:    pgconv.ToPGUUID(trainerID),
		ClientUserID: pgconv.ToPGUUID(clientUserID),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return program.ErrClientNotLinked
	}
	if err != nil {
		return fmt.Errorf("get trainer client: %w", err)
	}
	if link.Status == "blocked" {
		return program.ErrClientBlocked
	}
	// Active after all: the link changed between the two statements.
	return fmt.Errorf("set shares health: link %s of %s is %s but was not updated", trainerID, clientUserID, link.Status)
}

func (s *Store) UserIDByTelegram(ctx context.Context, telegramUserID string) (uuid.UUID, error) {
	userPG, err := s.q.GetAuthIdentityUserID(ctx, sqlc.GetAuthIdentityUserIDParams{
		Provider: auth.ProviderTelegram,
		Subject:  strings.TrimSpace(telegramUserID),
	})
	if err != nil {
		return uuid.Nil, err
	}
	return pgconv.FromPGUUID(userPG), nil
}

func (s *Store) UpdateUserAvatarFilePath(ctx context.Context, userID uuid.UUID, filePath string) error {
	if err := s.q.UpdateUserAvatarFilePath(ctx, sqlc.UpdateUserAvatarFilePathParams{
		ID:             pgconv.ToPGUUID(userID),
		AvatarFilePath: filePath,
	}); err != nil {
		return fmt.Errorf("update user avatar: %w", err)
	}
	return nil
}

func (s *Store) AcceptInvite(ctx context.Context, token, telegramUserID, displayName string) (AcceptInviteResult, error) {
	return s.acceptInvite(ctx, token, func(ctx context.Context, q *sqlc.Queries) (uuid.UUID, error) {
		userID, _, err := s.resolveTelegramUser(ctx, q, telegramUserID, displayName)
		return userID, err
	})
}

// AcceptInviteAsUser accepts the invite for an existing account (the signed-in
// app user) and grants it the client role when missing. ErrUserNotFound means
// the account does not exist.
func (s *Store) AcceptInviteAsUser(ctx context.Context, token string, userID uuid.UUID) (AcceptInviteResult, error) {
	return s.acceptInvite(ctx, token, func(ctx context.Context, q *sqlc.Queries) (uuid.UUID, error) {
		userPG := pgconv.ToPGUUID(userID)
		if _, err := q.GetUserByID(ctx, userPG); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return uuid.Nil, ErrUserNotFound
			}
			return uuid.Nil, fmt.Errorf("load user: %w", err)
		}
		if err := q.GrantUserRole(ctx, sqlc.GrantUserRoleParams{UserID: userPG, Role: auth.RoleClient}); err != nil {
			// The admin-exclusive trigger refuses the client role for an admin.
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == pgCheckViolationCode {
				return uuid.Nil, ErrAdminCannotAccept
			}
			return uuid.Nil, fmt.Errorf("grant client role: %w", err)
		}
		return userID, nil
	})
}

// acceptInvite runs the accept transaction shared by the bot and the app.
// resolveUser says who accepts, inside the transaction and after the invite is locked.
func (s *Store) acceptInvite(ctx context.Context, token string, resolveUser func(ctx context.Context, q *sqlc.Queries) (uuid.UUID, error)) (AcceptInviteResult, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return AcceptInviteResult{}, ErrInviteNotFound
	}

	now := time.Now().UTC()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return AcceptInviteResult{}, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	qtx := s.q.WithTx(tx)

	invite, err := qtx.GetTrainerInviteByTokenForUpdate(ctx, token)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AcceptInviteResult{}, ErrInviteNotFound
		}
		return AcceptInviteResult{}, fmt.Errorf("get invite: %w", err)
	}

	trainerID := pgconv.FromPGUUID(invite.TrainerID)
	trainerName, err := qtx.GetTrainerUserDisplayName(ctx, invite.TrainerID)
	if err != nil {
		return AcceptInviteResult{}, fmt.Errorf("trainer display name: %w", err)
	}

	userID, err := resolveUser(ctx, qtx)
	if err != nil {
		return AcceptInviteResult{}, err
	}

	trainerUserID, err := qtx.GetTrainerUserID(ctx, invite.TrainerID)
	if err != nil {
		return AcceptInviteResult{}, fmt.Errorf("trainer user id: %w", err)
	}
	if pgconv.FromPGUUID(trainerUserID) == userID {
		return AcceptInviteResult{}, ErrSelfInvite
	}

	if invite.ConsumedAt.Valid {
		consumedBy := pgconv.FromPGUUID(invite.ConsumedBy)
		if consumedBy != userID {
			return AcceptInviteResult{}, ErrInviteConsumed
		}
		result, err := s.ensureClientLink(ctx, qtx, trainerID, userID, trainerName)
		if err != nil {
			return AcceptInviteResult{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return AcceptInviteResult{}, fmt.Errorf("commit: %w", err)
		}
		return result, nil
	}

	if !invite.ExpiresAt.After(now) {
		return AcceptInviteResult{}, ErrInviteExpired
	}

	result, err := s.ensureClientLink(ctx, qtx, trainerID, userID, trainerName)
	if err != nil {
		return AcceptInviteResult{}, err
	}

	rows, err := qtx.ConsumeTrainerInvite(ctx, sqlc.ConsumeTrainerInviteParams{
		ID:         invite.ID,
		ConsumedAt: pgtype.Timestamptz{Time: now, Valid: true},
		ConsumedBy: pgconv.ToPGUUID(userID),
	})
	if err != nil {
		return AcceptInviteResult{}, fmt.Errorf("consume invite: %w", err)
	}
	if rows == 0 {
		return AcceptInviteResult{}, ErrInviteConsumed
	}

	if err := tx.Commit(ctx); err != nil {
		return AcceptInviteResult{}, fmt.Errorf("commit: %w", err)
	}
	return result, nil
}

func (s *Store) resolveTelegramUser(ctx context.Context, q *sqlc.Queries, telegramUserID, displayName string) (uuid.UUID, bool, error) {
	subject := strings.TrimSpace(telegramUserID)
	if subject == "" {
		return uuid.Nil, false, fmt.Errorf("telegram user id required")
	}

	userPG, err := q.GetAuthIdentityUserID(ctx, sqlc.GetAuthIdentityUserIDParams{
		Provider: auth.ProviderTelegram,
		Subject:  subject,
	})
	if err == nil {
		return pgconv.FromPGUUID(userPG), false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, fmt.Errorf("lookup telegram identity: %w", err)
	}

	userPG, err = q.InsertUser(ctx, sqlc.InsertUserParams{
		PrimaryEmail: nil,
		DisplayName:  normalizeDisplayName(displayName),
	})
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("insert client user: %w", err)
	}

	inserted, err := q.InsertAuthIdentityIfAbsent(ctx, sqlc.InsertAuthIdentityIfAbsentParams{
		UserID:   userPG,
		Provider: auth.ProviderTelegram,
		Subject:  subject,
	})
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("insert telegram identity: %w", err)
	}
	if inserted == 0 {
		// A concurrent accept created this identity first. The user row inserted
		// above is not linked to anything, so drop it and use the existing one.
		if err := q.DeleteUserWithoutIdentity(ctx, userPG); err != nil {
			return uuid.Nil, false, fmt.Errorf("delete orphan client user: %w", err)
		}
		existingPG, err := q.GetAuthIdentityUserID(ctx, sqlc.GetAuthIdentityUserIDParams{
			Provider: auth.ProviderTelegram,
			Subject:  subject,
		})
		if err != nil {
			return uuid.Nil, false, fmt.Errorf("lookup telegram identity after race: %w", err)
		}
		return pgconv.FromPGUUID(existingPG), false, nil
	}

	if err := q.InsertUserRole(ctx, sqlc.InsertUserRoleParams{
		UserID: userPG,
		Role:   auth.RoleClient,
	}); err != nil {
		return uuid.Nil, false, fmt.Errorf("grant client role: %w", err)
	}

	return pgconv.FromPGUUID(userPG), true, nil
}

func (s *Store) ensureClientLink(ctx context.Context, q *sqlc.Queries, trainerID, clientUserID uuid.UUID, trainerName string) (AcceptInviteResult, error) {
	link, err := q.GetTrainerClient(ctx, sqlc.GetTrainerClientParams{
		TrainerID:    pgconv.ToPGUUID(trainerID),
		ClientUserID: pgconv.ToPGUUID(clientUserID),
	})
	alreadyLinked := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return AcceptInviteResult{}, fmt.Errorf("get trainer client: %w", err)
	}
	if alreadyLinked && link.Status == "blocked" {
		return AcceptInviteResult{}, program.ErrClientBlocked
	}

	if !alreadyLinked {
		// New active link consumes a client slot: serialize and enforce the quota.
		// On failure the transaction rolls back, so the invite is not consumed.
		if err := subscription.LockTrainer(ctx, q, trainerID); err != nil {
			return AcceptInviteResult{}, err
		}
		if err := subscription.CheckQuota(ctx, q, trainerID, subscription.ResourceClients, subscription.OpCreate); err != nil {
			var qe *subscription.QuotaError
			if errors.As(err, &qe) {
				return AcceptInviteResult{}, ErrClientLimitReached
			}
			return AcceptInviteResult{}, err
		}
		if err := q.InsertTrainerClient(ctx, sqlc.InsertTrainerClientParams{
			TrainerID:    pgconv.ToPGUUID(trainerID),
			ClientUserID: pgconv.ToPGUUID(clientUserID),
		}); err != nil {
			return AcceptInviteResult{}, fmt.Errorf("insert trainer client: %w", err)
		}
	}

	return AcceptInviteResult{
		UserID:             clientUserID,
		TrainerID:          trainerID,
		TrainerDisplayName: trainerName,
		AlreadyLinked:      alreadyLinked,
	}, nil
}

func newInviteToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("random token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func normalizeDisplayName(name string) string {
	name = displayname.Clean(name)
	if name == "" {
		return "Client"
	}
	return name
}

// inviteTokenFromInput pulls the invite token out of what a client pasted: the
// bare token, inv_<token>, or an invite link carrying start=inv_<token>.
func inviteTokenFromInput(raw string) (string, error) {
	text := strings.TrimSpace(raw)
	if _, after, found := strings.Cut(text, "start="); found {
		text = after
		if end := strings.IndexFunc(text, func(r rune) bool { return r == '&' || unicode.IsSpace(r) }); end >= 0 {
			text = text[:end]
		}
	}
	token := strings.TrimPrefix(text, inviteTokenPrefix)
	if token == "" {
		return "", ErrInviteNotFound
	}
	for _, r := range token {
		if !isInviteTokenRune(r) {
			return "", ErrInviteNotFound
		}
	}
	return token, nil
}

// isInviteTokenRune reports whether r is in the base64 URL alphabet that newInviteToken uses.
func isInviteTokenRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_'
}

func inviteURL(botUsername, token string) string {
	username := strings.TrimPrefix(strings.TrimSpace(botUsername), "@")
	return fmt.Sprintf("https://t.me/%s?start=%s%s", username, inviteTokenPrefix, token)
}

func stringFromPtr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
