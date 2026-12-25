//go:build integration

package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"mentorix-backend/internal/auth"
	"mentorix-backend/internal/db/sqlc"
	"mentorix-backend/internal/leaderboard"
	"mentorix-backend/internal/notification"
)

const reportedEvent = "leaderboard_reported"

type reportRow struct {
	id, result, reporter uuid.UUID
	reason, comment      string
	createdAt            time.Time
	resolvedAt           *time.Time
	resolvedBy           *uuid.UUID
}

func reportRows(t *testing.T, pool *pgxpool.Pool) []reportRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT id, program_block_leaderboard_result_id, reporter_user_id,
		reason, comment, created_at, resolved_at, resolved_by
		FROM mentorix.program_block_leaderboard_result_reports ORDER BY created_at, id`)
	if err != nil {
		t.Fatalf("report rows: %v", err)
	}
	var out []reportRow
	var r reportRow
	if _, err := pgx.ForEachRow(rows, []any{&r.id, &r.result, &r.reporter, &r.reason, &r.comment, &r.createdAt,
		&r.resolvedAt, &r.resolvedBy}, func() error {
		out = append(out, r)
		return nil
	}); err != nil {
		t.Fatalf("report rows: %v", err)
	}
	return out
}

func openReports(rows []reportRow) int {
	n := 0
	for _, r := range rows {
		if r.resolvedAt == nil {
			n++
		}
	}
	return n
}

func fakeResult() leaderboard.ReportRequest {
	return leaderboard.ReportRequest{Reason: leaderboard.ReportReasonFakeResult}
}

func (a arena) report(t *testing.T, client, result uuid.UUID, comment string) leaderboard.OwnReport {
	t.Helper()
	got, created, err := a.boards.ReportResult(context.Background(), client, result,
		leaderboard.ReportRequest{Reason: leaderboard.ReportReasonFakeResult, Comment: comment})
	if err != nil || !created {
		t.Fatalf("ReportResult: created %v, %v", created, err)
	}
	return got
}

func (a arena) queue(t *testing.T) leaderboard.AdminReportList {
	t.Helper()
	got, err := a.boards.ListReports(context.Background(), leaderboard.AdminListParams{Page: 1, Limit: 100})
	if err != nil {
		t.Fatalf("ListReports: %v", err)
	}
	return got
}

func (a arena) adminResolve(t *testing.T, admin, report uuid.UUID, action leaderboard.AdminAction, reason string) {
	t.Helper()
	if _, err := a.boards.AdminResolveReport(context.Background(), admin, report,
		leaderboard.AdminResolveRequest{Action: action, Reason: reason}); err != nil {
		t.Fatalf("AdminResolveReport %s: %v", action, err)
	}
}

func addAdmin(t *testing.T, pool *pgxpool.Pool, tag string) uuid.UUID {
	t.Helper()
	id := newClientWithIdentity(t, auth.NewStore(pool), auth.ProviderGoogle, "g-admin-"+tag, "")
	// The admin role is exclusive.
	execSQL(t, pool, "no client role", `DELETE FROM mentorix.user_roles WHERE user_id = $1`, id)
	execSQL(t, pool, "admin role", `INSERT INTO mentorix.user_roles (user_id, role) VALUES ($1, 'admin')`, id)
	return id
}

func addPhoto(t *testing.T, pool *pgxpool.Pool, user uuid.UUID) {
	t.Helper()
	execSQL(t, pool, "photo", `INSERT INTO mentorix.user_avatars (user_id, content_type, image, width, height, etag)
		VALUES ($1, 'image/jpeg', '\xffd8'::bytea, 512, 512, 'etag-1')`, user)
}

func photos(t *testing.T, pool *pgxpool.Pool, user uuid.UUID) int {
	t.Helper()
	return countRows(t, pool, `SELECT count(*) FROM mentorix.user_avatars WHERE user_id = $1`, user)
}

// assertOpenCounts requires the list's count to be the sum over the entries of the ranking.
func (a arena) assertOpenCounts(t *testing.T, board uuid.UUID, want int) {
	t.Helper()
	list, err := a.boards.TrainerList(context.Background(), a.trainer, a.programID)
	if err != nil {
		t.Fatalf("TrainerList: %v", err)
	}
	i := slices.IndexFunc(list.Items, func(item leaderboard.TrainerListItem) bool { return item.LeaderboardID == board })
	ranking := a.trainerRanking(t, board)
	sum := 0
	for _, e := range ranking.Entries {
		if e.OpenReportsCount != len(e.Reports) || e.Reports == nil {
			t.Errorf("entry counts %d, reports %+v", e.OpenReportsCount, e.Reports)
		}
		sum += e.OpenReportsCount
	}
	if i < 0 || list.Items[i].OpenReportsCount != want || ranking.OpenReportsCount != want || sum != want {
		t.Errorf("open reports: list %+v, ranking %d, entries %d, want %d", list.Items, ranking.OpenReportsCount, sum, want)
	}
}

func TestLeaderboardReports(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()

	t.Run("made, repeated, and made again after it was closed", func(t *testing.T) {
		f := newHideField(t, pool, "lbr-again")
		result := f.resultID(t, f.x, f.board)
		first := f.report(t, f.y, result, "  too heavy 💪🏽 👨‍👩‍👧 ")
		if first.ResultID != result || first.Reason != leaderboard.ReportReasonFakeResult ||
			first.Comment != "too heavy 💪🏽 👨‍👩‍👧" || first.CreatedAt.IsZero() {
			t.Errorf("report = %+v", first)
		}
		repeat, created, err := f.boards.ReportResult(ctx, f.y, result,
			leaderboard.ReportRequest{Reason: leaderboard.ReportReasonOther, Comment: "else"})
		if err != nil || created || repeat != first {
			t.Errorf("repeat = %+v, created %v, %v; want %+v unchanged", repeat, created, err, first)
		}
		f.report(t, f.z, result, "")
		messages := f.boardEvents(t, reportedEvent, f.board)
		if len(messages) != 1 || messages[0].userID != f.trainer || messages[0].dedupeKey != nil ||
			messages[0].payload["result_id"] != result.String() ||
			messages[0].payload["athlete_user_id"] != f.x.String() || len(messages[0].payload) != 4 {
			t.Fatalf("messages = %+v", messages)
		}
		for _, v := range messages[0].payload {
			if v == f.y.String() || v == f.z.String() {
				t.Errorf("the payload names a reporter: %v", messages[0].payload)
			}
		}

		for _, r := range reportRows(t, pool) {
			if r.result == result {
				if err := f.boards.ResolveReport(ctx, f.trainer, r.id); err != nil {
					t.Fatalf("ResolveReport: %v", err)
				}
			}
		}
		again := f.report(t, f.y, result, "")
		if again.ReportID == first.ReportID {
			t.Error("a closed report was returned")
		}
		if got := f.boardEvents(t, reportedEvent, f.board); len(got) != 1 || got[0].payload["report_id"] != again.ReportID.String() {
			t.Errorf("messages = %+v, want the waiting one to take the new report", got)
		}
	})

	t.Run("one message for an athlete and a leaderboard in 24 hours", func(t *testing.T) {
		f := newHideField(t, pool, "lbr-flood")
		addIdentity(t, pool, f.trainer, auth.ProviderTelegram, "662200")
		execSQL(t, pool, "empty queue", `DELETE FROM mentorix.notification_outbox`)
		rows := func() []outboxRow { return f.boardEvents(t, reportedEvent, f.board) }
		reenter := func() leaderboard.OwnReport {
			t.Helper()
			if err := f.boards.DeleteResult(ctx, f.x, f.board); err != nil {
				t.Fatalf("DeleteResult: %v", err)
			}
			f.mustPut(t, f.x, f.board, reps(30))
			return f.report(t, f.y, f.resultID(t, f.x, f.board), "")
		}
		sender := &recordingTelegram{}
		clock := &testClock{}
		w := notification.NewWorker(pool, sender, nil, notification.WithClock(clock.Now))
		drain := func() {
			clock.now = time.Now().Add(time.Second)
			drainOutbox(t, w)
		}
		sent := func() int {
			n := 0
			for _, m := range sender.messages {
				if m.chatID == 662200 {
					n++
				}
			}
			return n
		}

		f.report(t, f.y, f.resultID(t, f.x, f.board), "")
		second := reenter()
		if got := rows(); len(got) != 1 || got[0].status != "pending" || got[0].payload["report_id"] != second.ReportID.String() {
			t.Fatalf("after a re-entry, rows = %+v", got)
		}
		drain()
		reenter()
		drain()
		if got := rows(); len(got) != 1 || got[0].status != "sent" || sent() != 1 {
			t.Fatalf("after a sent one, rows = %+v, sent %d", got, sent())
		}
		// Another athlete of the same leaderboard has a message of their own.
		f.report(t, f.x, f.resultID(t, f.y, f.board), "")
		if got := rows(); len(got) != 2 {
			t.Fatalf("for another athlete, rows = %+v", got)
		}
		execSQL(t, pool, "yesterday", `UPDATE mentorix.notification_outbox SET sent_at = now() - interval '25 hours'`)
		execSQL(t, pool, "drop the other", `DELETE FROM mentorix.notification_outbox WHERE status = 'pending'`)
		reenter()
		if got := rows(); len(got) != 2 {
			t.Fatalf("a day after the sent one, rows = %+v", got)
		}
		execSQL(t, pool, "failed", `UPDATE mentorix.notification_outbox SET status = 'failed' WHERE status = 'pending'`)
		reenter()
		if got := rows(); len(got) != 2 {
			t.Fatalf("after a failed one, rows = %+v", got)
		}
		execSQL(t, pool, "old", `UPDATE mentorix.notification_outbox SET created_at = now() - interval '25 hours',
			sent_at = sent_at - interval '25 hours'`)
		reenter()
		if got := rows(); len(got) != 3 {
			t.Fatalf("a day after the failed one, rows = %+v", got)
		}
		execSQL(t, pool, "skipped", `UPDATE mentorix.notification_outbox SET status = 'skipped', attempts = 3,
			last_error = 'no open report' WHERE status = 'pending'`)
		reenter()
		var pending []outboxRow
		for _, r := range rows() {
			if r.status == "pending" {
				pending = append(pending, r)
			}
		}
		if len(rows()) != 3 || len(pending) != 1 || pending[0].attempts != 0 || pending[0].lastError != "" {
			t.Fatalf("after a skipped one, rows = %+v", rows())
		}
	})

	t.Run("another leaderboard of the trainer has its own message", func(t *testing.T) {
		f := newArena(t, pool, "lbr-boards", 2)
		x, y := f.athlete(t, "x"), f.athlete(t, "y")
		blocks := f.blocks(t)
		first := f.board(t, blocks[0].ID, leaderboard.ScoreTypeReps)
		second := f.board(t, blocks[1].ID, leaderboard.ScoreTypeReps)
		for _, board := range []uuid.UUID{first, second} {
			f.mustPut(t, x, board, reps(30))
			f.mustPut(t, y, board, reps(20))
			f.report(t, y, f.resultID(t, x, board), "")
		}
		for _, board := range []uuid.UUID{first, second} {
			if got := f.boardEvents(t, reportedEvent, board); len(got) != 1 || got[0].userID != f.trainer {
				t.Errorf("messages of %s = %+v", board, got)
			}
		}
	})

	t.Run("a row still waiting after 24 hours takes a new report", func(t *testing.T) {
		f := newHideField(t, pool, "lbr-waiting")
		f.report(t, f.y, f.resultID(t, f.x, f.board), "")
		execSQL(t, pool, "old and retried", `UPDATE mentorix.notification_outbox
			SET created_at = now() - interval '25 hours', attempts = 2, next_attempt_at = now() + interval '1 hour'
			WHERE payload->>'leaderboard_id' = $1`, f.board.String())
		before := f.boardEvents(t, reportedEvent, f.board)
		if len(before) != 1 || before[0].status != "pending" {
			t.Fatalf("rows before = %+v", before)
		}
		// A second report on an open result tells nobody, so the athlete enters again.
		if err := f.boards.DeleteResult(context.Background(), f.x, f.board); err != nil {
			t.Fatalf("DeleteResult: %v", err)
		}
		f.mustPut(t, f.x, f.board, reps(30))
		next := f.report(t, f.y, f.resultID(t, f.x, f.board), "")
		got := f.boardEvents(t, reportedEvent, f.board)
		if len(got) != 1 || got[0].id != before[0].id || got[0].payload["report_id"] != next.ReportID.String() {
			t.Fatalf("rows = %+v, want the waiting one with the new report", got)
		}
		if !got[0].createdAt.Equal(before[0].createdAt) || got[0].attempts != 2 ||
			!got[0].nextAttemptAt.Equal(before[0].nextAttemptAt) {
			t.Errorf("row = %+v, was %+v", got[0], before[0])
		}
	})

	t.Run("a skip decided before a new report does not end the row", func(t *testing.T) {
		f := newHideField(t, pool, "lbr-race")
		execSQL(t, pool, "empty queue", `DELETE FROM mentorix.notification_outbox`)
		f.report(t, f.y, f.resultID(t, f.x, f.board), "")
		q := sqlc.New(pool)
		now := time.Now().Add(time.Second)
		claimed, err := q.ClaimNotification(ctx, sqlc.ClaimNotificationParams{LeaseUntil: now.Add(time.Minute), Now: now})
		if err != nil || claimed.EventType != reportedEvent {
			t.Fatalf("claim = %+v, %v", claimed, err)
		}
		if err := f.boards.DeleteResult(ctx, f.x, f.board); err != nil {
			t.Fatalf("DeleteResult: %v", err)
		}
		f.mustPut(t, f.x, f.board, reps(30))
		f.report(t, f.y, f.resultID(t, f.x, f.board), "")
		n, err := q.FinishNotification(ctx, sqlc.FinishNotificationParams{
			Status: "skipped", LastError: "no open report", ID: claimed.ID, UserID: claimed.UserID,
			Attempts: claimed.Attempts, Payload: claimed.Payload,
		})
		if err != nil || n != 0 {
			t.Errorf("finish = %d, %v; want the row left for another claim", n, err)
		}
	})

	t.Run("the checks and their order", func(t *testing.T) {
		f := newHideField(t, pool, "lbr-checks")
		x := f.resultID(t, f.x, f.board)
		check := func(what string, user, result uuid.UUID, want error) {
			t.Helper()
			if _, _, err := f.boards.ReportResult(ctx, user, result, fakeResult()); !errors.Is(err, want) {
				t.Errorf("%s: %v, want %v", what, err, want)
			}
		}
		stranger := newArena(t, pool, "lbr-stranger", 1).athlete(t, "s")
		check("absent", f.y, uuid.New(), leaderboard.ErrNotFound)
		check("not taking part", stranger, x, leaderboard.ErrNotFound)
		check("own", f.x, x, leaderboard.ErrOwnReport)
		check("without a result", f.w, x, leaderboard.ErrLocked)
		for _, req := range []leaderboard.ReportRequest{
			{}, {Reason: "spam"},
			{Reason: leaderboard.ReportReasonOther, Comment: strings.Repeat("я", 501)},
			{Reason: leaderboard.ReportReasonOther, Comment: "a\u202eb"},
			{Reason: leaderboard.ReportReasonOther, Comment: "a\x00b"},
		} {
			if _, _, err := f.boards.ReportResult(ctx, f.y, x, req); !errors.Is(err, leaderboard.ErrInvalidInput) {
				t.Errorf("%q %q: %v", req.Reason, req.Comment, err)
			}
		}
		f.hide(t, x, "r")
		check("hidden", f.y, x, leaderboard.ErrNotFound)
		check("hidden and without a result", f.w, x, leaderboard.ErrNotFound)
		check("own hidden", f.x, x, leaderboard.ErrOwnReport)
		f.unhide(t, x)
		execSQL(t, pool, "block", `UPDATE mentorix.trainer_clients SET status = 'blocked' WHERE client_user_id = $1`, f.x)
		check("owner left", f.y, x, leaderboard.ErrNotFound)
		execSQL(t, pool, "unblock", `UPDATE mentorix.trainer_clients SET status = 'active' WHERE client_user_id = $1`, f.x)
		f.disable(t, f.blocks(t)[0].ID)
		check("leaderboard off", f.y, x, leaderboard.ErrNotFound)
		if rows := reportRows(t, pool); slices.ContainsFunc(rows, func(r reportRow) bool { return r.result == x }) {
			t.Errorf("rows after refusals = %+v", rows)
		}
	})

	t.Run("the trainer reads them, former participants' included", func(t *testing.T) {
		f := newHideField(t, pool, "lbr-trainer")
		x, y := f.resultID(t, f.x, f.board), f.resultID(t, f.y, f.board)
		first := f.report(t, f.y, x, "first")
		second := f.report(t, f.z, x, "second")
		f.report(t, f.x, y, "")
		f.assertOpenCounts(t, f.board, 3)
		execSQL(t, pool, "block", `UPDATE mentorix.trainer_clients SET status = 'blocked' WHERE client_user_id = $1`, f.x)
		f.assertOpenCounts(t, f.board, 3)

		ranking := f.trainerRanking(t, f.board)
		got := trainerEntryOf(t, ranking, f.x).Reports
		if len(got) != 2 || got[0].ReportID != first.ReportID || got[1].ReportID != second.ReportID ||
			got[0].Comment != "first" || got[0].Reason != leaderboard.ReportReasonFakeResult ||
			!got[0].CreatedAt.Equal(first.CreatedAt) ||
			got[0].Reporter != (leaderboard.Person{UserID: f.y, DisplayName: "y"}) {
			t.Errorf("reports = %+v", got)
		}
		if z := trainerEntryOf(t, ranking, f.z); z.OpenReportsCount != 0 {
			t.Errorf("an unreported entry = %+v", z)
		}
		if err := f.boards.ResolveReport(ctx, f.trainer, first.ReportID); err != nil {
			t.Fatalf("ResolveReport: %v", err)
		}
		f.assertOpenCounts(t, f.board, 2)
		if got := trainerEntryOf(t, f.trainerRanking(t, f.board), f.x).Reports; len(got) != 1 || got[0].ReportID != second.ReportID {
			t.Errorf("after resolve = %+v", got)
		}
	})

	t.Run("a hide closes every open report on the result", func(t *testing.T) {
		f := newHideField(t, pool, "lbr-hide")
		x, y := f.resultID(t, f.x, f.board), f.resultID(t, f.y, f.board)
		f.report(t, f.y, x, "")
		f.report(t, f.z, x, "")
		f.report(t, f.x, y, "")
		f.hide(t, x, "r")
		for _, r := range reportRows(t, pool) {
			switch {
			case r.result == x && (r.resolvedAt == nil || r.resolvedBy == nil || *r.resolvedBy != f.trainer):
				t.Errorf("report on the hidden result = %+v", r)
			case r.result == y && r.resolvedAt != nil:
				t.Errorf("report on another result = %+v", r)
			}
		}
		f.assertOpenCounts(t, f.board, 1)
		f.unhide(t, x)
		f.assertOpenCounts(t, f.board, 1)
	})

	t.Run("only the program's creator resolves, once", func(t *testing.T) {
		f := newHideField(t, pool, "lbr-owner")
		report := f.report(t, f.y, f.resultID(t, f.x, f.board), "")
		stranger := newArena(t, pool, "lbr-other", 1).trainer
		for name, err := range map[string]error{
			"stranger": f.boards.ResolveReport(ctx, stranger, report.ReportID),
			"absent":   f.boards.ResolveReport(ctx, f.trainer, uuid.New()),
		} {
			if !errors.Is(err, leaderboard.ErrNotFound) {
				t.Errorf("%s: %v, want ErrNotFound", name, err)
			}
		}
		state := func() reportRow {
			rows := reportRows(t, pool)
			i := slices.IndexFunc(rows, func(r reportRow) bool { return r.id == report.ReportID })
			return rows[i]
		}
		if state().resolvedAt != nil {
			t.Fatal("a refusal closed the report")
		}
		if err := f.boards.ResolveReport(ctx, f.trainer, report.ReportID); err != nil {
			t.Fatalf("ResolveReport: %v", err)
		}
		closed := state()
		if closed.resolvedAt == nil || closed.resolvedBy == nil || *closed.resolvedBy != f.trainer {
			t.Fatalf("closed = %+v", closed)
		}
		if err := f.boards.ResolveReport(ctx, f.trainer, report.ReportID); err != nil {
			t.Fatalf("repeat: %v", err)
		}
		if got := state(); !got.resolvedAt.Equal(*closed.resolvedAt) {
			t.Errorf("a repeat changed the report: %+v", got)
		}
		execSQL(t, pool, "delete program", `UPDATE mentorix.programs SET deleted_at = now() WHERE id = $1`, f.programID)
		if err := f.boards.ResolveReport(ctx, f.trainer, report.ReportID); !errors.Is(err, leaderboard.ErrNotFound) {
			t.Errorf("in a deleted program: %v", err)
		}
	})

	t.Run("the message to the trainer", func(t *testing.T) {
		f := newHideField(t, pool, "lbr-msg")
		addIdentity(t, pool, f.trainer, auth.ProviderTelegram, "661100")
		registerPhone(t, pool, f.trainer, uuid.New(), phoneA)
		execSQL(t, pool, "name", `UPDATE mentorix.users SET display_name = 'Игорь С.' WHERE id = $1`, f.x)
		execSQL(t, pool, "name", `UPDATE mentorix.users SET display_name = 'Reporter Name' WHERE id = $1`, f.y)
		execSQL(t, pool, "empty queue", `DELETE FROM mentorix.notification_outbox`)
		x := f.resultID(t, f.x, f.board)
		f.report(t, f.y, x, "secret comment")

		sender, push := &recordingTelegram{}, &recordingAPNs{}
		clock := &testClock{now: time.Now().Add(time.Second)}
		w := notification.NewWorker(pool, sender, nil, notification.WithClock(clock.Now), notification.WithPush(push))
		drainOutbox(t, w)
		want := telegramMessage{661100, "⚑ Жалоба на результат в Board: Игорь С."}
		if len(sender.messages) != 1 || sender.messages[0] != want || len(push.sent) != 0 {
			t.Fatalf("messages = %+v, pushes = %+v", sender.messages, push.sent)
		}
		assertRow(t, oneOutboxRow(t, pool), "sent", "")

		// Nothing is open any more when the next one is sent.
		execSQL(t, pool, "empty queue", `DELETE FROM mentorix.notification_outbox`)
		f.hide(t, x, "r")
		f.unhide(t, x)
		report := f.report(t, f.z, x, "")
		if err := f.boards.ResolveReport(ctx, f.trainer, report.ReportID); err != nil {
			t.Fatalf("ResolveReport: %v", err)
		}
		clock.now = time.Now().Add(time.Second)
		drainOutbox(t, w)
		assertRow(t, oneOutboxRow(t, pool), "skipped", "no open report")

		// A trainer without Telegram sees the count only, whatever phone they have.
		execSQL(t, pool, "empty queue", `DELETE FROM mentorix.notification_outbox`)
		execSQL(t, pool, "unlink", `DELETE FROM mentorix.auth_identities WHERE user_id = $1 AND provider = 'telegram'`, f.trainer)
		f.report(t, f.z, x, "")
		clock.now = time.Now().Add(time.Second)
		drainOutbox(t, w)
		assertRow(t, oneOutboxRow(t, pool), "skipped", "no telegram identity")
		if len(sender.messages) != 1 || len(push.sent) != 0 {
			t.Errorf("messages = %+v, pushes = %+v", sender.messages, push.sent)
		}
	})

	t.Run("the reported athlete never sees who reported", func(t *testing.T) {
		f := newHideField(t, pool, "lbr-private")
		execSQL(t, pool, "name", `UPDATE mentorix.users SET display_name = 'Reporter Name' WHERE id = $1`, f.w)
		f.mustPut(t, f.w, f.board, reps(5))
		x := f.resultID(t, f.x, f.board)
		report := f.report(t, f.w, x, "secret comment")
		// The reporter leaves the ranking, so that only the report could name them.
		if err := f.boards.DeleteResult(ctx, f.w, f.board); err != nil {
			t.Fatalf("DeleteResult: %v", err)
		}
		execSQL(t, pool, "block", `UPDATE mentorix.trainer_clients SET status = 'blocked' WHERE client_user_id = $1`, f.w)

		var answers []any
		answers = append(answers, f.get(t, f.x, f.board), f.listItem(t, f.x, f.board), f.mustPut(t, f.x, f.board, reps(31)))
		reaction, err := f.boards.PutReaction(ctx, f.x, f.resultID(t, f.y, f.board))
		if err != nil {
			t.Fatalf("PutReaction: %v", err)
		}
		days, err := leaderboard.NewStore(pool).DayResults(ctx, f.x,
			[]leaderboard.TrainerDay{{TrainerID: f.trainerID, DayKey: f.get(t, f.x, f.board).DayKey}})
		if err != nil {
			t.Fatalf("DayResults: %v", err)
		}
		for _, d := range days {
			answers = append(answers, d)
		}
		own := f.report(t, f.x, f.resultID(t, f.y, f.board), "")
		raw, err := json.Marshal(append(answers, reaction, own))
		if err != nil {
			t.Fatal(err)
		}
		for _, forbidden := range []string{f.w.String(), "Reporter Name", report.ReportID.String(), "secret comment"} {
			if strings.Contains(string(raw), forbidden) {
				t.Errorf("an answer contains %s: %s", forbidden, raw)
			}
		}
	})

	t.Run("twelve athletes at once make one message", func(t *testing.T) {
		f := newHideField(t, pool, "lbr-twelve")
		var reporters []uuid.UUID
		for i := range 12 {
			id := f.athlete(t, "r"+strconv.Itoa(i))
			f.mustPut(t, id, f.board, reps(1))
			reporters = append(reporters, id)
		}
		x := f.resultID(t, f.x, f.board)
		var wg sync.WaitGroup
		errs := make([]error, len(reporters))
		for i, id := range reporters {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _, errs[i] = f.boards.ReportResult(ctx, id, x, fakeResult())
			}()
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatalf("ReportResult: %v", err)
		}
		if got := len(f.boardEvents(t, reportedEvent, f.board)); got != 1 {
			t.Errorf("messages = %d, want 1", got)
		}
		f.assertOpenCounts(t, f.board, 12)
	})

	t.Run("the same athlete twice at once", func(t *testing.T) {
		f := newHideField(t, pool, "lbr-twice")
		x := f.resultID(t, f.x, f.board)
		var wg sync.WaitGroup
		var got [8]leaderboard.OwnReport
		var created [8]bool
		var errs [8]error
		for i := range got {
			wg.Add(1)
			go func() {
				defer wg.Done()
				got[i], created[i], errs[i] = f.boards.ReportResult(ctx, f.y, x, fakeResult())
			}()
		}
		wg.Wait()
		if err := errors.Join(errs[:]...); err != nil {
			t.Fatalf("ReportResult: %v", err)
		}
		made := 0
		for i := range got {
			if created[i] {
				made++
			}
			if got[i].ReportID != got[0].ReportID {
				t.Errorf("reports differ: %+v", got)
			}
		}
		if made != 1 || len(f.boardEvents(t, reportedEvent, f.board)) != 1 {
			t.Errorf("created %d times", made)
		}
		f.assertOpenCounts(t, f.board, 1)
	})
}

func TestLeaderboardReports_admin(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()
	admin := addAdmin(t, pool, "queue")
	clearReports := func(t *testing.T) {
		t.Helper()
		execSQL(t, pool, "clear", `DELETE FROM mentorix.program_block_leaderboard_result_reports`)
	}

	t.Run("open reports, oldest first, in pages", func(t *testing.T) {
		clearReports(t)
		f := newHideField(t, pool, "lbra-list")
		execSQL(t, pool, "program", `UPDATE mentorix.programs SET name = 'Base', name_ru = 'База' WHERE id = $1`, f.programID)
		execSQL(t, pool, "trainer", `UPDATE mentorix.users SET display_name = 'Coach' WHERE id = $1`, f.trainer)
		addPhoto(t, pool, f.x)
		x, y := f.resultID(t, f.x, f.board), f.resultID(t, f.y, f.board)
		first := f.report(t, f.y, x, "one")
		second := f.report(t, f.z, x, "two")
		third := f.report(t, f.x, y, "three")

		got := f.queue(t)
		ids := func(list leaderboard.AdminReportList) []uuid.UUID {
			var out []uuid.UUID
			for _, item := range list.Items {
				out = append(out, item.ReportID)
			}
			return out
		}
		if !slices.Equal(ids(got), []uuid.UUID{first.ReportID, second.ReportID, third.ReportID}) ||
			got.Pagination.Total != 3 || got.Pagination.TotalPages != 1 {
			t.Fatalf("queue = %+v", got)
		}
		item := got.Items[0]
		if item.Comment != "one" || item.Reason != leaderboard.ReportReasonFakeResult ||
			item.Reporter != (leaderboard.Person{UserID: f.y, DisplayName: "y"}) ||
			item.Result.ResultID != x || *item.Result.Score.Reps != 30 ||
			item.Result.ScoreType != leaderboard.ScoreTypeReps || item.Result.Hidden != nil ||
			item.Athlete.UserID != f.x || item.Athlete.DisplayName != "x" || item.Athlete.AvatarURL == nil ||
			item.Leaderboard != (leaderboard.AdminReportLeaderboard{LeaderboardID: f.board, Title: "Board"}) ||
			item.Program != (leaderboard.AdminReportProgram{ProgramID: f.programID, Name: "Base", NameRu: "База"}) ||
			item.Trainer != (leaderboard.Person{UserID: f.trainer, DisplayName: "Coach"}) {
			t.Errorf("item = %+v", item)
		}

		// Equal times are told apart by id, the same way on every page.
		execSQL(t, pool, "same time", `UPDATE mentorix.program_block_leaderboard_result_reports SET created_at = now()`)
		all := ids(f.queue(t))
		var paged []uuid.UUID
		for page := 1; page <= 3; page++ {
			list, err := f.boards.ListReports(ctx, leaderboard.AdminListParams{Page: page, Limit: 1})
			if err != nil {
				t.Fatalf("ListReports: %v", err)
			}
			if list.Pagination.TotalPages != 3 || list.Pagination.Page != page {
				t.Errorf("pagination = %+v", list.Pagination)
			}
			paged = append(paged, ids(list)...)
		}
		if !slices.Equal(all, paged) || !slices.IsSortedFunc(all, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) }) {
			t.Errorf("all %v, paged %v", all, paged)
		}
		past, err := f.boards.ListReports(ctx, leaderboard.AdminListParams{Page: 9, Limit: 10})
		if err != nil || past.Items == nil || len(past.Items) != 0 || past.Pagination.Total != 3 {
			t.Errorf("past the end = %+v, %v", past, err)
		}
	})

	t.Run("former participants and switched off leaderboards are listed, deleted programs are not", func(t *testing.T) {
		clearReports(t)
		f := newHideField(t, pool, "lbra-scope")
		report := f.report(t, f.y, f.resultID(t, f.x, f.board), "")
		execSQL(t, pool, "block", `UPDATE mentorix.trainer_clients SET status = 'blocked' WHERE client_user_id IN ($1, $2)`, f.x, f.y)
		f.disable(t, f.blocks(t)[0].ID)
		if got := f.queue(t); len(got.Items) != 1 {
			t.Fatalf("queue = %+v", got)
		}
		execSQL(t, pool, "delete program", `UPDATE mentorix.programs SET deleted_at = now() WHERE id = $1`, f.programID)
		if got := f.queue(t); len(got.Items) != 0 || got.Pagination.Total != 0 {
			t.Errorf("queue = %+v", got)
		}
		for _, action := range []leaderboard.AdminAction{leaderboard.ActionDismiss, leaderboard.ActionHideResult, leaderboard.ActionRemoveAvatar} {
			_, err := f.boards.AdminResolveReport(ctx, admin, report.ReportID, leaderboard.AdminResolveRequest{Action: action})
			if !errors.Is(err, leaderboard.ErrNotFound) {
				t.Errorf("%s in a deleted program: %v", action, err)
			}
		}
		if openReports(reportRows(t, pool)) != 1 {
			t.Error("the report was closed")
		}
	})

	t.Run("dismiss closes one report, and a repeat changes nothing", func(t *testing.T) {
		clearReports(t)
		f := newHideField(t, pool, "lbra-dismiss")
		x := f.resultID(t, f.x, f.board)
		addPhoto(t, pool, f.x)
		first := f.report(t, f.y, x, "")
		f.report(t, f.z, x, "")
		resolved, err := f.boards.AdminResolveReport(ctx, admin, first.ReportID,
			leaderboard.AdminResolveRequest{Action: leaderboard.ActionDismiss, Reason: "ignored"})
		if err != nil || resolved != (leaderboard.ResolvedReport{ResultID: x, AthleteUserID: f.x}) {
			t.Fatalf("resolve = %+v, %v", resolved, err)
		}
		before := reportRows(t, pool)
		f.adminResolve(t, admin, first.ReportID, leaderboard.ActionDismiss, "")
		after := reportRows(t, pool)
		if openReports(after) != 1 || !after[0].resolvedAt.Equal(*before[0].resolvedAt) || *after[0].resolvedBy != admin {
			t.Errorf("rows = %+v", after)
		}
		if len(f.hiddenRows(t, f.x, f.board)) != 0 || photos(t, pool, f.x) != 1 {
			t.Error("dismiss did more than close")
		}
		for name, req := range map[string]leaderboard.AdminResolveRequest{
			"unknown action": {Action: "ban"},
			"no action":      {},
			"bad reason":     {Action: leaderboard.ActionHideResult, Reason: "a\nb"},
			"blank reason":   {Action: leaderboard.ActionHideResult, Reason: "  "},
			"long reason":    {Action: leaderboard.ActionHideResult, Reason: strings.Repeat("a", 201)},
		} {
			if _, err := f.boards.AdminResolveReport(ctx, admin, first.ReportID, req); !errors.Is(err, leaderboard.ErrInvalidInput) {
				t.Errorf("%s: %v", name, err)
			}
		}
		if _, err := f.boards.AdminResolveReport(ctx, admin, uuid.New(),
			leaderboard.AdminResolveRequest{Action: leaderboard.ActionDismiss}); !errors.Is(err, leaderboard.ErrNotFound) {
			t.Errorf("absent: %v", err)
		}
	})

	t.Run("hide_result hides and closes all reports", func(t *testing.T) {
		clearReports(t)
		f := newHideField(t, pool, "lbra-hide")
		x := f.resultID(t, f.x, f.board)
		first := f.report(t, f.y, x, "")
		f.report(t, f.z, x, "")
		f.adminResolve(t, admin, first.ReportID, leaderboard.ActionHideResult, "")
		rows := f.hiddenRows(t, f.x, f.board)
		if len(rows) != 1 || rows[0].reason != "" || *rows[0].hiddenBy != admin || openReports(reportRows(t, pool)) != 0 {
			t.Fatalf("hidden %+v, reports %+v", rows, reportRows(t, pool))
		}
		if my := f.get(t, f.x, f.board).MyResult; my.Hidden == nil || my.Hidden.Reason != "" || my.Rank != nil {
			t.Errorf("my_result = %+v", my)
		}

		// A closed report refuses, with or without a reason, and nothing changes.
		refused := func(reason string) {
			t.Helper()
			_, err := f.boards.AdminResolveReport(ctx, admin, first.ReportID,
				leaderboard.AdminResolveRequest{Action: leaderboard.ActionHideResult, Reason: reason})
			if !errors.Is(err, leaderboard.ErrReportResolved) {
				t.Errorf("hide of a closed report = %v, want ErrReportResolved", err)
			}
		}
		f.unhide(t, x)
		f.report(t, f.y, x, "")
		refused("")
		refused("again")
		if got := f.hiddenRows(t, f.x, f.board); len(got) != 0 || openReports(reportRows(t, pool)) != 1 {
			t.Errorf("after refusals: hidden %+v, reports %+v", got, reportRows(t, pool))
		}

		// An open report on a hidden athlete: without a reason the hide stays as it is.
		f.hide(t, x, "trainer's")
		f.mustPut(t, f.x, f.board, reps(31))
		kept := f.hiddenRows(t, f.x, f.board)[0]
		reopen := func() {
			t.Helper()
			execSQL(t, pool, "reopen", `UPDATE mentorix.program_block_leaderboard_result_reports
				SET resolved_at = NULL, resolved_by = NULL WHERE id = $1`, first.ReportID)
		}
		reopen()
		f.adminResolve(t, admin, first.ReportID, leaderboard.ActionHideResult, "")
		if got := f.hiddenRows(t, f.x, f.board)[0]; got.reason != "trainer's" || !got.hiddenAt.Equal(kept.hiddenAt) ||
			!got.edited || *got.hiddenBy != f.trainer || openReports(reportRows(t, pool)) != 0 {
			t.Errorf("hide = %+v, was %+v", got, kept)
		}
		reopen()
		f.adminResolve(t, admin, first.ReportID, leaderboard.ActionHideResult, " admin's ")
		if got := f.hiddenRows(t, f.x, f.board)[0]; got.reason != "admin's" || *got.hiddenBy != admin || got.edited {
			t.Errorf("hide = %+v", got)
		}
	})

	t.Run("remove_avatar removes the uploaded photo and closes this report", func(t *testing.T) {
		clearReports(t)
		f := newHideField(t, pool, "lbra-avatar")
		x := f.resultID(t, f.x, f.board)
		addPhoto(t, pool, f.x)
		addPhoto(t, pool, f.y)
		first := f.report(t, f.y, x, "")
		f.report(t, f.z, x, "")
		f.adminResolve(t, admin, first.ReportID, leaderboard.ActionRemoveAvatar, "")
		if photos(t, pool, f.x) != 0 || photos(t, pool, f.y) != 1 || openReports(reportRows(t, pool)) != 1 ||
			len(f.hiddenRows(t, f.x, f.board)) != 0 {
			t.Fatalf("reports %+v", reportRows(t, pool))
		}
		addPhoto(t, pool, f.x)
		_, err := f.boards.AdminResolveReport(ctx, admin, first.ReportID,
			leaderboard.AdminResolveRequest{Action: leaderboard.ActionRemoveAvatar})
		if !errors.Is(err, leaderboard.ErrReportResolved) || photos(t, pool, f.x) != 1 || openReports(reportRows(t, pool)) != 1 {
			t.Errorf("a closed report = %v, want ErrReportResolved and no change", err)
		}
	})
}

func TestLeaderboardReports_concurrency(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()
	const lockUser = `SELECT 1 FROM mentorix.users WHERE id = $1 FOR UPDATE`
	const lockResult = `SELECT 1 FROM mentorix.program_block_leaderboard_results WHERE id = $1 FOR NO KEY UPDATE`
	const dropResults = `DELETE FROM mentorix.program_block_leaderboard_results WHERE client_user_id = $1`
	store := auth.NewStore(pool)
	admin := addAdmin(t, pool, "conc")

	t.Run("a report that waited for a hide is refused", func(t *testing.T) {
		f := newHideField(t, pool, "lbrc-hide-first")
		x := f.resultID(t, f.x, f.board)
		tx := holdTx(t, pool)
		mustExec(t, tx, lockResult, x)
		mustExec(t, tx, `INSERT INTO mentorix.program_block_leaderboard_hidden_clients
			(program_block_leaderboard_id, client_user_id, hidden_at, hidden_by, reason)
			VALUES ($1, $2, clock_timestamp(), $3, 'r')`, f.board, f.x, f.trainer)
		done := startWaiting(t, pool, func() error {
			_, _, err := f.boards.ReportResult(ctx, f.y, x, fakeResult())
			return err
		})
		if err := finish(t, tx, done); !errors.Is(err, leaderboard.ErrNotFound) {
			t.Errorf("ReportResult = %v, want ErrNotFound", err)
		}
		if n := len(f.boardEvents(t, reportedEvent, f.board)); n != 0 {
			t.Errorf("messages = %d", n)
		}
	})

	t.Run("a hide that waited for a report closes it", func(t *testing.T) {
		f := newHideField(t, pool, "lbrc-report-first")
		x := f.resultID(t, f.x, f.board)
		tx := holdTx(t, pool)
		mustExec(t, tx, lockResult, x)
		mustExec(t, tx, `INSERT INTO mentorix.program_block_leaderboard_result_reports
			(program_block_leaderboard_result_id, reporter_user_id, reason) VALUES ($1, $2, 'other')`, x, f.y)
		done := startWaiting(t, pool, func() error { return f.boards.HideResult(ctx, f.trainer, x, "r") })
		if err := finish(t, tx, done); err != nil {
			t.Fatalf("HideResult: %v", err)
		}
		f.assertOpenCounts(t, f.board, 0)
	})

	t.Run("trainer and admin resolve at once", func(t *testing.T) {
		f := newHideField(t, pool, "lbrc-both")
		x := f.resultID(t, f.x, f.board)
		for i, action := range []leaderboard.AdminAction{
			leaderboard.ActionDismiss, leaderboard.ActionHideResult, leaderboard.ActionRemoveAvatar,
		} {
			report := f.report(t, f.y, x, "")
			var wg sync.WaitGroup
			var trainerErr, adminErr error
			wg.Add(2)
			go func() {
				defer wg.Done()
				trainerErr = f.boards.ResolveReport(ctx, f.trainer, report.ReportID)
			}()
			go func() {
				defer wg.Done()
				_, adminErr = f.boards.AdminResolveReport(ctx, admin, report.ReportID,
					leaderboard.AdminResolveRequest{Action: action})
			}()
			wg.Wait()
			// The trainer may have closed it first.
			if action != leaderboard.ActionDismiss && errors.Is(adminErr, leaderboard.ErrReportResolved) {
				adminErr = nil
			}
			if trainerErr != nil || adminErr != nil || openReports(reportRows(t, pool)) != 0 {
				t.Fatalf("round %d: %v, %v", i, trainerErr, adminErr)
			}
			if action == leaderboard.ActionHideResult {
				f.unhide(t, x)
			}
		}
	})

	t.Run("an action that waited for the report to be closed is refused", func(t *testing.T) {
		for i, action := range []leaderboard.AdminAction{leaderboard.ActionHideResult, leaderboard.ActionRemoveAvatar} {
			f := newHideField(t, pool, "lbrc-closed"+strconv.Itoa(i))
			addPhoto(t, pool, f.x)
			report := f.report(t, f.y, f.resultID(t, f.x, f.board), "")
			tx := holdTx(t, pool)
			mustExec(t, tx, `UPDATE mentorix.program_block_leaderboard_result_reports
				SET resolved_at = now() WHERE id = $1`, report.ReportID)
			done := startWaiting(t, pool, func() error {
				_, err := f.boards.AdminResolveReport(ctx, admin, report.ReportID,
					leaderboard.AdminResolveRequest{Action: action})
				return err
			})
			if err := finish(t, tx, done); !errors.Is(err, leaderboard.ErrReportResolved) {
				t.Errorf("%s = %v, want ErrReportResolved", action, err)
			}
			if len(f.hiddenRows(t, f.x, f.board)) != 0 || photos(t, pool, f.x) != 1 {
				t.Errorf("%s acted", action)
			}
		}
	})

	// The deletion holds the account and then cascades to the result. A write that took the
	// result before the athlete's account would deadlock here.
	t.Run("the reported athlete is being deleted during a resolve", func(t *testing.T) {
		for i, action := range []leaderboard.AdminAction{
			leaderboard.ActionDismiss, leaderboard.ActionHideResult, leaderboard.ActionRemoveAvatar,
		} {
			f := newHideField(t, pool, "lbrc-athlete"+strconv.Itoa(i))
			report := f.report(t, f.y, f.resultID(t, f.x, f.board), "")
			tx := holdTx(t, pool)
			mustExec(t, tx, lockUser, f.x)
			done := startWaiting(t, pool, func() error {
				_, err := f.boards.AdminResolveReport(ctx, admin, report.ReportID,
					leaderboard.AdminResolveRequest{Action: action})
				return err
			})
			mustExec(t, tx, dropResults, f.x)
			if err := finish(t, tx, done); !errors.Is(err, leaderboard.ErrNotFound) {
				t.Errorf("%s = %v, want ErrNotFound", action, err)
			}
		}
	})

	t.Run("the reporter is being deleted during their report", func(t *testing.T) {
		f := newHideField(t, pool, "lbrc-reporter-lock")
		x := f.resultID(t, f.x, f.board)
		tx := holdTx(t, pool)
		mustExec(t, tx, lockUser, f.y)
		done := startWaiting(t, pool, func() error {
			_, _, err := f.boards.ReportResult(ctx, f.y, x, fakeResult())
			return err
		})
		mustExec(t, tx, dropResults, f.y)
		if err := finish(t, tx, done); !errors.Is(err, leaderboard.ErrLocked) {
			t.Errorf("ReportResult = %v, want the answer of the checks made again", err)
		}
	})

	t.Run("real deletions during reports and resolves", func(t *testing.T) {
		for round := range 4 {
			f := newHideField(t, pool, "lbrc-real"+strconv.Itoa(round))
			x := f.resultID(t, f.x, f.board)
			seeded := f.report(t, f.z, x, "")
			race := func(victim uuid.UUID, ops ...func() error) {
				t.Helper()
				var wg sync.WaitGroup
				errs := make([]error, len(ops))
				var deleteErr error
				wg.Add(len(ops) + 1)
				for i, op := range ops {
					go func() {
						defer wg.Done()
						errs[i] = op()
					}()
				}
				go func() {
					defer wg.Done()
					_, deleteErr = store.DeleteClientAccount(ctx, victim, "")
				}()
				wg.Wait()
				if deleteErr != nil {
					t.Fatalf("delete: %v", deleteErr)
				}
				// A report whose checks ran across the deletion of its author finds them without a
				// result (ErrLocked) before it finds them gone.
				for _, err := range errs {
					if err != nil && !errors.Is(err, leaderboard.ErrNotFound) &&
						!errors.Is(err, leaderboard.ErrReportResolved) && !(round == 0 && errors.Is(err, leaderboard.ErrLocked)) {
						t.Fatalf("round %d: %v", round, err)
					}
				}
			}
			report := func() error {
				_, _, err := f.boards.ReportResult(ctx, f.y, x, fakeResult())
				return err
			}
			resolve := func(action leaderboard.AdminAction) func() error {
				return func() error {
					_, err := f.boards.AdminResolveReport(ctx, admin, seeded.ReportID,
						leaderboard.AdminResolveRequest{Action: action})
					return err
				}
			}
			trainer := func() error { return f.boards.ResolveReport(ctx, f.trainer, seeded.ReportID) }
			switch round {
			case 0: // the reporter of the report being written
				race(f.y, report, trainer, resolve(leaderboard.ActionDismiss))
			case 1: // the reporter of the report being resolved
				race(f.z, resolve(leaderboard.ActionHideResult), trainer, report)
			case 2:
				race(f.x, report, resolve(leaderboard.ActionHideResult), trainer)
			case 3:
				race(f.x, report, resolve(leaderboard.ActionRemoveAvatar))
			}
			for _, r := range reportRows(t, pool) {
				if r.result == x && ((round == 0 && r.reporter == f.y) || (round == 1 && r.reporter == f.z) || round >= 2) {
					t.Errorf("round %d: a row remains %+v", round, r)
				}
			}
		}
	})

	t.Run("accounts deleted after the writes", func(t *testing.T) {
		f := newHideField(t, pool, "lbrc-after")
		x, y := f.resultID(t, f.x, f.board), f.resultID(t, f.y, f.board)
		f.report(t, f.y, x, "")
		second := f.report(t, f.x, y, "")
		resolver := addAdmin(t, pool, "leaving")
		f.adminResolve(t, resolver, second.ReportID, leaderboard.ActionHideResult, "r")

		// An admin cannot delete their account in the app, so the role is taken away first.
		execSQL(t, pool, "not an admin", `DELETE FROM mentorix.user_roles WHERE user_id = $1`, resolver)
		execSQL(t, pool, "a client", `INSERT INTO mentorix.user_roles (user_id, role) VALUES ($1, 'client')`, resolver)
		if _, err := store.DeleteClientAccount(ctx, resolver, ""); err != nil {
			t.Fatalf("delete the resolver: %v", err)
		}
		i := slices.IndexFunc(reportRows(t, pool), func(r reportRow) bool { return r.id == second.ReportID })
		if i < 0 || reportRows(t, pool)[i].resolvedAt == nil || reportRows(t, pool)[i].resolvedBy != nil {
			t.Errorf("after the resolver: %+v", reportRows(t, pool))
		}
		if _, err := store.DeleteClientAccount(ctx, f.x, ""); err != nil {
			t.Fatalf("delete the athlete: %v", err)
		}
		if n := countRows(t, pool, `SELECT count(*) FROM mentorix.program_block_leaderboard_result_reports r
			WHERE r.reporter_user_id = $1 OR r.program_block_leaderboard_result_id = $2`, f.x, x); n != 0 {
			t.Errorf("rows of the deleted athlete = %d", n)
		}
		f.assertOpenCounts(t, f.board, 0)
		addIdentity(t, pool, f.trainer, auth.ProviderTelegram, "662200")
		// The earlier steps left many rows; only this trainer's reports matter here.
		execSQL(t, pool, "other rows", `DELETE FROM mentorix.notification_outbox
			WHERE event_type <> 'leaderboard_reported' OR user_id <> $1`, f.trainer)
		w, sender, _ := newWorkerUnderTest(pool)
		drainOutbox(t, w)
		if len(sender.messages) != 0 || len(outboxRows(t, pool)) == 0 {
			t.Errorf("a message about deleted reports = %+v", sender.messages)
		}
		for _, row := range outboxRows(t, pool) {
			assertRow(t, row, "skipped", "no open report")
		}
	})

	t.Run("a Telegram link merge leaves no rows", func(t *testing.T) {
		f := newHideField(t, pool, "lbrc-merge")
		app := newClientWithIdentity(t, store, auth.ProviderGoogle, "g-lbrc-merge", "")
		telegram := newClientWithIdentity(t, store, auth.ProviderTelegram, "663300", "")
		// A former participant: a result, a report on it and one of their own.
		execSQL(t, pool, "result", `INSERT INTO mentorix.program_block_leaderboard_results
			(program_block_leaderboard_id, client_user_id, reps, rank_value) VALUES ($1, $2, 9, -9)`, f.board, app)
		old := f.resultID(t, app, f.board)
		for _, pair := range [][2]uuid.UUID{{old, f.y}, {f.resultID(t, f.x, f.board), app}} {
			execSQL(t, pool, "report", `INSERT INTO mentorix.program_block_leaderboard_result_reports
				(program_block_leaderboard_result_id, reporter_user_id, reason) VALUES ($1, $2, 'other')`, pair[0], pair[1])
		}
		got, err := store.LinkTelegram(ctx, app, "663300")
		if err != nil || got != telegram {
			t.Fatalf("LinkTelegram = %v, %v", got, err)
		}
		if rows := reportRows(t, pool); slices.ContainsFunc(rows, func(r reportRow) bool { return r.result == old || r.reporter == app }) {
			t.Errorf("rows = %+v", rows)
		}
		f.assertOpenCounts(t, f.board, 0)
	})
}
