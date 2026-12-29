//go:build integration

package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	"mentorix-backend/internal/auth"
	"mentorix-backend/internal/clientcompletion"
	httpx "mentorix-backend/internal/http"
	"mentorix-backend/internal/leaderboard"
	"mentorix-backend/internal/program"
	"mentorix-backend/internal/trainerclient"
)

const arenaSecret = "arena-secret"

// arena is a published program with leaderboards and the services that read it.
type arena struct {
	boardProgram
	trainerID uuid.UUID
	boards    *leaderboard.Service
	app       *trainerclient.Service
	prefix    string
}

func newArena(t *testing.T, pool *pgxpool.Pool, prefix string, blocks int) arena {
	t.Helper()
	p := newBoardProgram(t, pool, prefix, blocks)
	a := arena{
		boardProgram: p,
		boards:       leaderboard.NewService(pool, arenaSecret),
		app: trainerclient.NewService(pool, program.NewService(pool), trainerclient.InviteSettings{},
			trainerclient.NewMemoryActiveTrainerStore()),
		prefix: prefix,
	}
	if err := pool.QueryRow(context.Background(), `SELECT id FROM mentorix.trainers WHERE user_id = $1`, p.trainer).
		Scan(&a.trainerID); err != nil {
		t.Fatalf("trainer id: %v", err)
	}
	return a
}

// publishUpdate publishes a new version; the draft needs a name first.
func (a arena) publishUpdate(t *testing.T) {
	t.Helper()
	execSQL(t, a.pool, "name", `UPDATE mentorix.programs SET name = 'P', name_ru = 'П', category = 'endurance', difficulty = 'beginner' WHERE id = $1`, a.programID)
	if _, err := a.svc.PublishUpdate(context.Background(), a.trainer, a.programID); err != nil {
		t.Fatalf("PublishUpdate: %v", err)
	}
}

// athlete adds a linked client with the program assigned at its latest version.
func (a arena) athlete(t *testing.T, name string) uuid.UUID {
	t.Helper()
	id, _ := seedAssignedClient(t, a.pool, a.trainer, a.prefix+"-"+name)
	execSQL(t, a.pool, "name", `UPDATE mentorix.users SET display_name = $2 WHERE id = $1`, id, name)
	a.assign(t, id, a.programID)
	return id
}

func (a arena) assign(t *testing.T, client, programID uuid.UUID) {
	t.Helper()
	if _, err := a.store.SetClientProgramAssignment(context.Background(), a.trainer, a.trainerID, client, &programID); err != nil {
		t.Fatalf("assign: %v", err)
	}
}

// board switches a leaderboard on and returns its id.
func (a arena) board(t *testing.T, blockID uuid.UUID, typ leaderboard.ScoreType) uuid.UUID {
	t.Helper()
	d := a.mustSet(t, blockID, "Board", typ)
	return boardBlock(t, d, blockID).Leaderboard.LeaderboardID
}

func (a arena) version(t *testing.T, client uuid.UUID) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := a.pool.QueryRow(context.Background(), `
SELECT program_version_id FROM mentorix.program_assignments WHERE client_user_id = $1 AND trainer_id = $2`,
		client, a.trainerID).Scan(&id); err != nil {
		t.Fatalf("assigned version: %v", err)
	}
	return id
}

func (a arena) put(client, board, version uuid.UUID, score leaderboard.Score) (leaderboard.ResultResponse, error) {
	return a.boards.PutResult(context.Background(), client, board,
		leaderboard.ResultRequest{ProgramVersionID: version, Score: score})
}

func reps(n int) leaderboard.Score { return leaderboard.Score{Reps: &n} }

func (a arena) mustPut(t *testing.T, client, board uuid.UUID, score leaderboard.Score) leaderboard.ResultResponse {
	t.Helper()
	got, err := a.put(client, board, a.version(t, client), score)
	if err != nil {
		t.Fatalf("PutResult: %v", err)
	}
	return got
}

func (a arena) get(t *testing.T, client, board uuid.UUID) leaderboard.Ranking {
	t.Helper()
	got, err := a.boards.Get(context.Background(), client, board)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	return got
}

// assertHidden requires the same answer from every athlete endpoint of one leaderboard.
func (a arena) assertHidden(t *testing.T, client, board uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	if _, err := a.boards.Get(ctx, client, board); !errors.Is(err, leaderboard.ErrNotFound) {
		t.Errorf("Get: %v, want ErrNotFound", err)
	}
	if _, err := a.put(client, board, uuid.New(), reps(1)); !errors.Is(err, leaderboard.ErrNotFound) {
		t.Errorf("PutResult: %v, want ErrNotFound", err)
	}
	if err := a.boards.DeleteResult(ctx, client, board); err != nil {
		t.Errorf("DeleteResult: %v, want nil like for any leaderboard", err)
	}
	list, err := a.boards.List(ctx, client, nil)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, item := range list.Items {
		if item.LeaderboardID == board {
			t.Error("the list holds the leaderboard")
		}
	}
}

func listedBoards(t *testing.T, a arena, client uuid.UUID) []uuid.UUID {
	t.Helper()
	list, err := a.boards.List(context.Background(), client, &a.programID)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	ids := []uuid.UUID{}
	for _, item := range list.Items {
		ids = append(ids, item.LeaderboardID)
	}
	slices.SortFunc(ids, func(x, y uuid.UUID) int { return strings.Compare(x.String(), y.String()) })
	return ids
}

// goFilterBoards is what FilterDetailForClient shows of the assigned version, limited to
// the blocks with a leaderboard that is on.
func goFilterBoards(t *testing.T, a arena, client uuid.UUID) []uuid.UUID {
	t.Helper()
	visible, err := a.store.GetVersionDetailForClient(context.Background(), a.version(t, client), client)
	if err != nil {
		t.Fatalf("GetVersionDetailForClient: %v", err)
	}
	byKey := map[uuid.UUID]uuid.UUID{}
	rows, err := a.pool.Query(context.Background(), `
SELECT block_key, id FROM mentorix.program_block_leaderboards WHERE program_id = $1 AND disabled_at IS NULL`, a.programID)
	if err != nil {
		t.Fatalf("boards: %v", err)
	}
	var key, id uuid.UUID
	if _, err := pgx.ForEachRow(rows, []any{&key, &id}, func() error { byKey[key] = id; return nil }); err != nil {
		t.Fatalf("boards: %v", err)
	}
	ids := []uuid.UUID{}
	for _, w := range visible.Weeks {
		for _, day := range w.Days {
			for _, b := range day.Blocks {
				if id, ok := byKey[b.BlockKey]; ok {
					ids = append(ids, id)
				}
			}
		}
	}
	slices.SortFunc(ids, func(x, y uuid.UUID) int { return strings.Compare(x.String(), y.String()) })
	return ids
}

// programBoards is the leaderboards the client program names.
func programBoards(t *testing.T, a arena, client uuid.UUID) []uuid.UUID {
	t.Helper()
	got, err := a.app.GetClientProgram(context.Background(), client, a.trainerID)
	if err != nil {
		t.Fatalf("GetClientProgram: %v", err)
	}
	ids := []uuid.UUID{}
	for _, w := range got.Program.Weeks {
		for _, day := range w.Days {
			for _, b := range day.Blocks {
				if b.Leaderboard != nil {
					ids = append(ids, b.Leaderboard.LeaderboardID)
				}
			}
		}
	}
	slices.SortFunc(ids, func(x, y uuid.UUID) int { return strings.Compare(x.String(), y.String()) })
	return ids
}

func TestBlockLeaderboard_readsAndVisibility(t *testing.T) {
	pool, url := NewPoolWithURL(t)
	ctx := context.Background()

	t.Run("participants are the athletes the Go filter shows the block to", func(t *testing.T) {
		a := newArena(t, pool, "lbv-who", 3)
		blocks := a.blocks(t)
		old := a.athlete(t, "old")
		// A fourth block, published after "old" was assigned.
		d, err := createSingleBlockStore(ctx, a.store, a.trainer, a.programID, a.weekID, a.dayID,
			program.DayExerciseInput{ExerciseID: a.exerciseID})
		if err != nil {
			t.Fatalf("add block: %v", err)
		}
		a.publishUpdate(t)
		newBlock := d.Weeks[0].Days[0].Blocks[3]
		x, y := a.athlete(t, "x"), a.athlete(t, "y")
		if _, err := a.store.SetBlockClients(ctx, a.trainer, a.programID, a.weekID, blocks[1].ID, []uuid.UUID{y}); err != nil {
			t.Fatalf("restrict: %v", err)
		}
		shared := a.board(t, blocks[0].ID, leaderboard.ScoreTypeReps)
		onlyY := a.board(t, blocks[1].ID, leaderboard.ScoreTypeReps)
		off := a.board(t, blocks[2].ID, leaderboard.ScoreTypeReps)
		a.disable(t, blocks[2].ID)
		added := a.board(t, newBlock.ID, leaderboard.ScoreTypeReps)

		for name, client := range map[string]uuid.UUID{"old": old, "x": x, "y": y} {
			want := goFilterBoards(t, a, client)
			if got := listedBoards(t, a, client); !slices.Equal(got, want) {
				t.Errorf("%s: list %v, Go filter %v", name, got, want)
			}
			if got := programBoards(t, a, client); !slices.Equal(got, want) {
				t.Errorf("%s: client program %v, Go filter %v", name, got, want)
			}
		}
		if n := len(listedBoards(t, a, y)); n != 3 {
			t.Fatalf("y sees %d leaderboards, want 3", n)
		}
		a.assertHidden(t, x, onlyY)
		a.assertHidden(t, old, added)
		a.assertHidden(t, x, off)
		a.assertHidden(t, x, uuid.New())
		if got := a.get(t, x, shared); got.ParticipantsCount != 3 {
			t.Errorf("participants of the shared block = %d, want 3", got.ParticipantsCount)
		}

		ranking, err := a.boards.TrainerRanking(ctx, a.trainer, a.programID, added)
		if err != nil {
			t.Fatalf("TrainerRanking: %v", err)
		}
		if ranking.OutdatedCount != 1 || ranking.ParticipantsCount != 2 {
			t.Errorf("outdated=%d participants=%d, want 1 and 2", ranking.OutdatedCount, ranking.ParticipantsCount)
		}
		// x lacks onlyY because it is hidden, not because the version is old.
		ranking, err = a.boards.TrainerRanking(ctx, a.trainer, a.programID, onlyY)
		if err != nil {
			t.Fatalf("TrainerRanking: %v", err)
		}
		if ranking.OutdatedCount != 0 || ranking.ParticipantsCount != 1 {
			t.Errorf("outdated=%d participants=%d, want 0 and 1", ranking.OutdatedCount, ranking.ParticipantsCount)
		}

		// An inactive link, no assignment, another trainer's client, a deleted program.
		stranger := newArena(t, pool, "lbv-who-other", 1).athlete(t, "s")
		a.assertHidden(t, stranger, shared)
		unassigned, _ := seedAssignedClient(t, pool, a.trainer, "lbv-who-unassigned")
		a.assertHidden(t, unassigned, shared)
		execSQL(t, pool, "block link", `UPDATE mentorix.trainer_clients SET status = 'blocked' WHERE client_user_id = $1`, x)
		a.assertHidden(t, x, shared)
		if got := a.get(t, y, shared); got.ParticipantsCount != 2 {
			t.Errorf("participants after the block = %d, want 2", got.ParticipantsCount)
		}
		execSQL(t, pool, "delete program", `UPDATE mentorix.programs SET deleted_at = now() WHERE id = $1`, a.programID)
		a.assertHidden(t, y, shared)
		if _, err := a.boards.TrainerList(ctx, a.trainer, a.programID); !errors.Is(err, leaderboard.ErrProgramNotFound) {
			t.Errorf("trainer list of a deleted program: %v", err)
		}
	})

	t.Run("trainer list and full ranking", func(t *testing.T) {
		a := newArena(t, pool, "lbv-trainer", 2)
		blocks := a.blocks(t)
		anna, boris, carl := a.athlete(t, "anna"), a.athlete(t, "boris"), a.athlete(t, "carl")
		first := a.board(t, blocks[0].ID, leaderboard.ScoreTypeReps)
		a.board(t, blocks[1].ID, leaderboard.ScoreTypeTime)
		a.disable(t, blocks[1].ID)
		a.mustPut(t, anna, first, reps(10))
		a.mustPut(t, boris, first, reps(20))
		execSQL(t, pool, "unlink", `UPDATE mentorix.trainer_clients SET status = 'blocked' WHERE client_user_id = $1`, boris)

		list, err := a.boards.TrainerList(ctx, a.trainer, a.programID)
		// The switched off one has no result, so it is left out.
		if err != nil || len(list.Items) != 1 {
			t.Fatalf("TrainerList = %+v, %v", list, err)
		}
		item := list.Items[0]
		if item.LeaderboardID != first || !item.Enabled || item.ParticipantsCount != 2 || item.SubmittedCount != 1 ||
			item.BlockType == nil || *item.BlockType != "single" || item.WeekNumber == nil || *item.WeekNumber != 1 ||
			item.DayNumber == nil || *item.DayNumber != 1 || item.LastResultAt == nil || item.HiddenCount != 0 || item.OpenReportsCount != 0 {
			t.Errorf("item = %+v", item)
		}
		got, err := a.boards.TrainerRanking(ctx, a.trainer, a.programID, first)
		if err != nil {
			t.Fatalf("TrainerRanking: %v", err)
		}
		if len(got.Entries) != 2 || len(got.NotSubmitted) != 1 || got.NotSubmitted[0].UserID != carl {
			t.Fatalf("ranking = %+v", got)
		}
		in, out := got.Entries[0], got.Entries[1]
		if in.UserID != anna || in.Rank == nil || *in.Rank != 1 || !in.IsParticipant || in.VersionNumber == nil || *in.VersionNumber != 1 {
			t.Errorf("participant entry = %+v", in)
		}
		if out.UserID != boris || out.Rank != nil || out.IsParticipant || out.DisplayName != "boris" || *out.Score.Reps != 20 {
			t.Errorf("former entry = %+v", out)
		}

		// The block leaves the tree: week and day come from the newest version with it.
		execSQL(t, pool, "drop from the tree", `DELETE FROM mentorix.program_week_day_blocks WHERE id = $1`, blocks[0].ID)
		got, err = a.boards.TrainerRanking(ctx, a.trainer, a.programID, first)
		if err != nil || got.WeekNumber == nil || *got.WeekNumber != 1 || got.BlockType == nil {
			t.Errorf("after the block left the tree: %+v, %v", got, err)
		}

		other := newArena(t, pool, "lbv-trainer-other", 1)
		for name, err := range map[string]error{
			"list":    func() error { _, err := a.boards.TrainerList(ctx, other.trainer, a.programID); return err }(),
			"ranking": func() error { _, err := a.boards.TrainerRanking(ctx, other.trainer, a.programID, first); return err }(),
		} {
			if !errors.Is(err, leaderboard.ErrProgramNotFound) {
				t.Errorf("%s of another trainer: %v", name, err)
			}
		}
		if _, err := other.boards.TrainerRanking(ctx, other.trainer, other.programID, first); !errors.Is(err, leaderboard.ErrNotFound) {
			t.Errorf("another program's leaderboard: %v", err)
		}
	})

	t.Run("trainer list and switched off leaderboards", func(t *testing.T) {
		a := newArena(t, pool, "lbv-off", 5)
		blocks := a.blocks(t)
		anna, boris := a.athlete(t, "anna"), a.athlete(t, "boris")
		on := a.board(t, blocks[0].ID, leaderboard.ScoreTypeReps)
		empty := a.board(t, blocks[1].ID, leaderboard.ScoreTypeReps)
		withResult := a.board(t, blocks[2].ID, leaderboard.ScoreTypeReps)
		onlyHidden := a.board(t, blocks[3].ID, leaderboard.ScoreTypeReps)
		onlyFormer := a.board(t, blocks[4].ID, leaderboard.ScoreTypeReps)
		a.mustPut(t, anna, withResult, reps(10))
		a.mustPut(t, anna, onlyHidden, reps(10))
		a.hide(t, a.resultID(t, anna, onlyHidden), "Wrong weight")
		a.mustPut(t, boris, onlyFormer, reps(10))
		execSQL(t, pool, "unlink", `UPDATE mentorix.trainer_clients SET status = 'blocked' WHERE client_user_id = $1`, boris)
		for _, b := range blocks[1:5] {
			a.disable(t, b.ID)
		}

		listed := func() map[uuid.UUID]bool {
			t.Helper()
			list, err := a.boards.TrainerList(ctx, a.trainer, a.programID)
			if err != nil {
				t.Fatalf("TrainerList: %v", err)
			}
			enabled := map[uuid.UUID]bool{}
			for _, item := range list.Items {
				enabled[item.LeaderboardID] = item.Enabled
			}
			return enabled
		}
		want := map[uuid.UUID]bool{on: true, withResult: false, onlyHidden: false, onlyFormer: false}
		if got := listed(); !maps.Equal(got, want) {
			t.Errorf("listed (id: enabled) = %v, want %v without %v", got, want, empty)
		}

		// An open page of the left out one still loads.
		ranking, err := a.boards.TrainerRanking(ctx, a.trainer, a.programID, empty)
		if err != nil || ranking.LeaderboardID != empty || ranking.Enabled || len(ranking.Entries) != 0 {
			t.Errorf("TrainerRanking of the left out one = %+v, %v", ranking, err)
		}

		a.mustSet(t, blocks[1].ID, "Board", leaderboard.ScoreTypeReps)
		want[empty] = true
		if got := listed(); !maps.Equal(got, want) {
			t.Errorf("after switching on = %v, want %v", got, want)
		}
	})

	t.Run("athlete reads over HTTP", func(t *testing.T) {
		a := newArena(t, pool, "lbv-http", 1)
		block := a.blocks(t)[0]
		x, y := a.athlete(t, "Xena"), a.athlete(t, "Yuri")
		execSQL(t, pool, "avatar", `UPDATE mentorix.users SET avatar_file_path = 'p.jpg' WHERE id = $1`, x)
		board := a.board(t, block.ID, leaderboard.ScoreTypeReps)
		a.mustPut(t, x, board, reps(12))

		e := echo.New()
		e.HTTPErrorHandler = httpx.ErrorHandler
		leaderboard.NewHandlers(a.boards, pool, arenaSecret).Mount(e)
		call := func(user uuid.UUID, path string) (int, string) {
			signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{
				Issuer: auth.Issuer, Subject: user.String(), ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
			}).SignedString([]byte(arenaSecret))
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set(echo.HeaderAuthorization, "Bearer "+signed)
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)
			return rec.Code, rec.Body.String()
		}
		for _, path := range []string{"/client/leaderboards", "/client/leaderboards/" + board.String()} {
			code, body := call(y, path)
			if code != http.StatusOK {
				t.Fatalf("%s: %d %s", path, code, body)
			}
			for _, forbidden := range []string{"Xena", `"user_id"`, `"display_name"`} {
				if strings.Contains(body, forbidden) {
					t.Errorf("locked %s contains %s: %s", path, forbidden, body)
				}
			}
			if !strings.Contains(body, `"avatar_url":"/users/`+x.String()) {
				t.Errorf("locked %s has no teaser: %s", path, body)
			}
		}
		open := a.get(t, x, board)
		if open.Locked || open.Block.BlockType != "single" || len(open.Block.Exercises) != 1 ||
			open.Block.Exercises[0].ExerciseID != a.exerciseID || open.Entries[0].DisplayName != "Xena" {
			t.Errorf("open ranking = %+v", open)
		}
		if code, body := call(a.trainer, "/trainer/programs/"+a.programID.String()+"/leaderboards"); code != http.StatusOK {
			t.Errorf("trainer list: %d %s", code, body)
		}
		if code, _ := call(y, "/trainer/programs/"+a.programID.String()+"/leaderboards"+"/"+board.String()); code != http.StatusForbidden && code != http.StatusNotFound {
			t.Errorf("athlete on the trainer ranking: %d", code)
		}
	})

	t.Run("client program, next day and completions", func(t *testing.T) {
		a := newArena(t, pool, "lbv-exist", 2)
		blocks := a.blocks(t)
		x, y := a.athlete(t, "x"), a.athlete(t, "y")
		completions := clientcompletion.NewService(pool)
		summary := func() *trainerclient.ClientTrainerProgramSummary {
			items, err := a.app.ListClientTrainers(ctx, x)
			if err != nil || len(items) != 1 || items[0].ProgramSummary == nil {
				t.Fatalf("ListClientTrainers = %+v, %v", items, err)
			}
			return items[0].ProgramSummary
		}
		marked := func() []clientcompletion.LeaderboardResult {
			items, err := completions.List(ctx, x, time.Now().Add(-time.Hour).Format(time.RFC3339), time.Now().Add(time.Hour).Format(time.RFC3339))
			if err != nil || len(items) != 1 {
				t.Fatalf("completions = %+v, %v", items, err)
			}
			one, err := completions.Get(ctx, x, items[0].CompletionID.String())
			if err != nil {
				t.Fatalf("completion: %v", err)
			}
			if len(one.LeaderboardResults) != len(items[0].LeaderboardResults) {
				t.Errorf("get and list differ: %+v %+v", one.LeaderboardResults, items[0].LeaderboardResults)
			}
			return items[0].LeaderboardResults
		}

		if summary().HasLeaderboardNext {
			t.Error("has_leaderboard_next without a leaderboard")
		}
		if got := programBoards(t, a, x); len(got) != 0 {
			t.Errorf("client program boards = %v", got)
		}
		board := a.board(t, blocks[0].ID, leaderboard.ScoreTypeReps)
		if !summary().HasLeaderboardNext {
			t.Error("has_leaderboard_next = false with a leaderboard on the next day")
		}
		view, err := a.app.GetClientProgram(ctx, x, a.trainerID)
		if err != nil {
			t.Fatalf("GetClientProgram: %v", err)
		}
		ref := view.Program.Weeks[0].Days[0].Blocks[0].Leaderboard
		if ref == nil || ref.LeaderboardID != board || ref.Title != "Board" || ref.ScoreType != leaderboard.ScoreTypeReps {
			t.Errorf("client block leaderboard = %+v", ref)
		}
		if _, err := a.app.CompleteClientDay(ctx, x, a.trainerID, requestFor(view, view.Program.Weeks[0].Days[0].DayKey, "done")); err != nil {
			t.Fatalf("CompleteClientDay: %v", err)
		}
		if summary().HasLeaderboardNext {
			t.Error("has_leaderboard_next after the day was marked")
		}
		if got := marked(); len(got) != 0 {
			t.Errorf("leaderboard_results without a result = %+v", got)
		}
		a.mustPut(t, y, board, reps(30))
		a.mustPut(t, x, board, reps(10))
		got := marked()
		if len(got) != 1 || got[0].LeaderboardID != board || got[0].Rank == nil || *got[0].Rank != 2 ||
			got[0].ParticipantsCount != 2 || *got[0].Score.Reps != 10 || got[0].SubmittedAt.IsZero() {
			t.Fatalf("leaderboard_results = %+v", got)
		}
		a.disable(t, blocks[0].ID)
		if got := marked(); len(got) != 0 {
			t.Errorf("leaderboard_results of a switched off leaderboard = %+v", got)
		}
		// A mark of an earlier program stays without results.
		a.mustSet(t, blocks[0].ID, "Board", leaderboard.ScoreTypeReps)
		second := newBoardProgramFor(t, a)
		a.assign(t, x, second)
		if got := marked(); len(got) != 0 {
			t.Errorf("leaderboard_results of an earlier program = %+v", got)
		}
	})

	t.Run("a fixed number of queries", func(t *testing.T) {
		cpool, counter := newCountingPool(t, url)
		a := newArena(t, pool, "lbv-count", 4)
		blocks := a.blocks(t)
		x, y := a.athlete(t, "x"), a.athlete(t, "y")
		view, err := a.app.GetClientProgram(ctx, x, a.trainerID)
		if err != nil {
			t.Fatalf("GetClientProgram: %v", err)
		}
		if _, err := a.app.CompleteClientDay(ctx, x, a.trainerID, requestFor(view, view.Program.Weeks[0].Days[0].DayKey, "done")); err != nil {
			t.Fatalf("CompleteClientDay: %v", err)
		}
		boards := leaderboard.NewService(cpool, arenaSecret)
		completions := clientcompletion.NewService(cpool)
		app := trainerclient.NewService(cpool, program.NewService(cpool), trainerclient.InviteSettings{},
			trainerclient.NewMemoryActiveTrainerStore())
		first := a.board(t, blocks[0].ID, leaderboard.ScoreTypeReps)
		a.mustPut(t, x, first, reps(1))
		a.mustPut(t, y, first, reps(2))

		reads := map[string]func() error{
			"list":         func() error { _, err := boards.List(ctx, x, nil); return err },
			"get":          func() error { _, err := boards.Get(ctx, x, first); return err },
			"trainer list": func() error { _, err := boards.TrainerList(ctx, a.trainer, a.programID); return err },
			"ranking":      func() error { _, err := boards.TrainerRanking(ctx, a.trainer, a.programID, first); return err },
			"completions": func() error {
				_, err := completions.List(ctx, x, time.Now().Add(-time.Hour).Format(time.RFC3339), time.Now().Add(time.Hour).Format(time.RFC3339))
				return err
			},
			"trainers": func() error { _, err := app.ListClientTrainers(ctx, x); return err },
		}
		limits := map[string]int{"list": 2, "get": 3, "trainer list": 4, "ranking": 6, "completions": 3}
		count := func() map[string]int {
			out := map[string]int{}
			for name, read := range reads {
				counter.reset()
				if err := read(); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				out[name] = counter.count()
				t.Logf("%s: %d: %s", name, out[name], counter.statements())
			}
			return out
		}
		one := count()
		for _, b := range blocks[1:] {
			id := a.board(t, b.ID, leaderboard.ScoreTypeReps)
			a.mustPut(t, x, id, reps(1))
			a.mustPut(t, y, id, reps(2))
		}
		four := count()
		for name := range reads {
			if one[name] != four[name] {
				t.Errorf("%s: %d queries with one leaderboard, %d with four", name, one[name], four[name])
			}
			if limit, ok := limits[name]; ok && four[name] > limit {
				t.Errorf("%s: %d queries, want at most %d", name, four[name], limit)
			}
		}

		// A second trainer adds the queries of its summary and none for leaderboards.
		counter.reset()
		if _, err := app.ListClientTrainers(ctx, x); err != nil {
			t.Fatal(err)
		}
		other := newArena(t, pool, "lbv-count-other", 1)
		execSQL(t, pool, "link", `INSERT INTO mentorix.trainer_clients (trainer_id, client_user_id, status) VALUES ($1, $2, 'active')`, other.trainerID, x)
		other.assign(t, x, other.programID)
		counter.reset()
		if _, err := app.ListClientTrainers(ctx, x); err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(counter.statements(), "ListClientParticipations"); n != 1 {
			t.Errorf("leaderboard reads for two trainers = %d, want 1", n)
		}
	})
}

func ptrTo[T any](v T) *T { return &v }

// newBoardProgramFor publishes a second program of the arena's trainer.
func newBoardProgramFor(t *testing.T, a arena) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	draft, err := a.store.CreateDraft(ctx, a.trainer)
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	d, err := createSingleBlockStore(ctx, a.store, a.trainer, draft.ID, draft.Weeks[0].ID, draft.Weeks[0].Days[0].ID,
		program.DayExerciseInput{ExerciseID: a.exerciseID})
	if err != nil {
		t.Fatalf("block: %v", err)
	}
	if _, err := a.store.PublishFromDraft(ctx, d.ID, a.trainer, d); err != nil {
		t.Fatalf("publish: %v", err)
	}
	return d.ID
}

// commitHook records the statements of a pool and runs afterCommit once, right after a
// transaction of the pool has committed.
type commitHook struct {
	statements  []string
	afterCommit func()
}

type commitHookKey struct{}

func (h *commitHook) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	h.statements = append(h.statements, data.SQL)
	return context.WithValue(ctx, commitHookKey{}, data.SQL)
}

func (h *commitHook) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if sql, _ := ctx.Value(commitHookKey{}).(string); sql == "commit" && h.afterCommit != nil {
		hook := h.afterCommit
		h.afterCommit = nil
		hook()
	}
}

// newCommitHookPool is used by one goroutine at a time.
func newCommitHookPool(t *testing.T, url string) (*pgxpool.Pool, *commitHook) {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatalf("parse config: %v", err)
	}
	hook := &commitHook{}
	cfg.ConnConfig.Tracer = hook
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool, hook
}

func TestBlockLeaderboard_results(t *testing.T) {
	pool, url := NewPoolWithURL(t)
	ctx := context.Background()

	row := func(t *testing.T, client, board uuid.UUID) string {
		t.Helper()
		var raw []byte
		if err := pool.QueryRow(ctx, `SELECT to_jsonb(r) FROM mentorix.program_block_leaderboard_results r
			WHERE client_user_id = $1 AND program_block_leaderboard_id = $2`, client, board).Scan(&raw); err != nil {
			t.Fatalf("result row: %v", err)
		}
		return string(raw)
	}
	resultCount := func(t *testing.T, board uuid.UUID) int {
		t.Helper()
		return countRows(t, pool, `SELECT count(*) FROM mentorix.program_block_leaderboard_results WHERE program_block_leaderboard_id = $1`, board)
	}

	lockBoard := func(t *testing.T, tx pgx.Tx, board uuid.UUID) {
		t.Helper()
		mustExec(t, tx, `SELECT 1 FROM mentorix.program_block_leaderboards WHERE id = $1 FOR UPDATE`, board)
	}
	// whileWaiting runs meanwhile once op waits for the leaderboard, past its first check.
	whileWaiting := func(t *testing.T, board uuid.UUID, op func() error, meanwhile func()) error {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		lockBoard(t, tx, board)
		done := make(chan error, 1)
		go func() { done <- op() }()
		waitForLockWait(t, pool)
		meanwhile()
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
		select {
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
			t.Fatal("did not finish after the lock was released")
			return nil
		}
	}

	t.Run("write, repeat, change, delete", func(t *testing.T) {
		a := newArena(t, pool, "lbr-write", 1)
		x, y := a.athlete(t, "x"), a.athlete(t, "y")
		board := a.board(t, a.blocks(t)[0].ID, leaderboard.ScoreTypeLoadKg)
		load := func(kg float64) leaderboard.Score { return leaderboard.Score{LoadKg: &kg} }

		got := a.mustPut(t, x, board, load(102.5))
		if got.PreviousRank != nil || got.Locked || got.MyResult == nil || got.MyResult.Rank == nil || *got.MyResult.Rank != 1 || *got.MyResult.Score.LoadKg != 102.5 {
			t.Fatalf("first result = %+v", got)
		}
		before := row(t, x, board)
		got = a.mustPut(t, x, board, load(102.5))
		if got.PreviousRank == nil || *got.PreviousRank != 1 || got.MyResult.Rank == nil || *got.MyResult.Rank != 1 {
			t.Errorf("repeat = %+v", got)
		}
		if after := row(t, x, board); after != before {
			t.Errorf("the same result changed the row: %s -> %s", before, after)
		}
		a.mustPut(t, y, board, load(100))
		got = a.mustPut(t, y, board, load(110))
		if got.PreviousRank == nil || *got.PreviousRank != 2 || got.MyResult.Rank == nil || *got.MyResult.Rank != 1 || !got.MyResult.ModifiedAt.After(got.MyResult.SubmittedAt) {
			t.Errorf("improved = %+v previous %v", got.MyResult, got.PreviousRank)
		}
		// Equal results share a place, the earlier first.
		a.mustPut(t, y, board, load(102.5))
		edited, err := a.boards.PutResult(ctx, x, board, leaderboard.ResultRequest{
			ProgramVersionID: a.version(t, x), Score: load(102.5), Note: "edited later",
		})
		if err != nil {
			t.Fatalf("edit: %v", err)
		}
		if edited.Entries[0].UserID != x || edited.Entries[0].Rank != 1 || edited.Entries[1].Rank != 1 {
			t.Errorf("tie = %+v", edited.Entries)
		}

		if err := a.boards.DeleteResult(ctx, x, board); err != nil {
			t.Fatalf("DeleteResult: %v", err)
		}
		if err := a.boards.DeleteResult(ctx, x, board); err != nil {
			t.Fatalf("DeleteResult again: %v", err)
		}
		if view := a.get(t, x, board); !view.Locked || view.SubmittedCount != 1 {
			t.Errorf("after delete = %+v", view)
		}

		// A former participant keeps the result, is not ranked, and comes back with it.
		execSQL(t, pool, "block", `UPDATE mentorix.trainer_clients SET status = 'blocked' WHERE client_user_id = $1`, y)
		if view := a.get(t, x, board); view.SubmittedCount != 0 || view.ParticipantsCount != 1 || resultCount(t, board) != 1 {
			t.Errorf("with y gone = %+v, %d rows", view, resultCount(t, board))
		}
		execSQL(t, pool, "unblock", `UPDATE mentorix.trainer_clients SET status = 'active' WHERE client_user_id = $1`, y)
		if view := a.get(t, x, board); view.SubmittedCount != 1 {
			t.Errorf("with y back = %+v", view)
		}
	})

	t.Run("an athlete can always remove the own result", func(t *testing.T) {
		a := newArena(t, pool, "lbr-remove", 1)
		block := a.blocks(t)[0]
		x, y := a.athlete(t, "x"), a.athlete(t, "y")
		board := a.board(t, block.ID, leaderboard.ScoreTypeReps)
		for name, leave := range map[string]func(){
			"switched off": func() { a.disable(t, block.ID) },
			"left the program": func() {
				execSQL(t, pool, "block link", `UPDATE mentorix.trainer_clients SET status = 'blocked' WHERE client_user_id = $1`, x)
			},
			"block hidden": func() {
				execSQL(t, pool, "hide", `INSERT INTO mentorix.program_block_clients (program_id, block_key, client_user_id)
					VALUES ($1, $2, $3)`, a.programID, block.BlockKey, y)
			},
		} {
			a.mustSet(t, block.ID, "Board", leaderboard.ScoreTypeReps)
			execSQL(t, pool, "restore link", `UPDATE mentorix.trainer_clients SET status = 'active' WHERE client_user_id = $1`, x)
			execSQL(t, pool, "unhide", `DELETE FROM mentorix.program_block_clients WHERE program_id = $1`, a.programID)
			a.mustPut(t, x, board, reps(5))
			a.mustPut(t, y, board, reps(6))
			leave()
			if err := a.boards.DeleteResult(ctx, x, board); err != nil {
				t.Errorf("%s: %v", name, err)
			}
			if n := resultCount(t, board); n != 1 {
				t.Errorf("%s: %d results, want only the other athlete's", name, n)
			}
		}
		if err := a.boards.DeleteResult(ctx, x, uuid.New()); err != nil {
			t.Errorf("unknown leaderboard: %v", err)
		}
	})

	t.Run("removing a result while the leaderboard is locked", func(t *testing.T) {
		a := newArena(t, pool, "lbr-nolock", 1)
		block := a.blocks(t)[0]
		x := a.athlete(t, "x")
		board := a.board(t, block.ID, leaderboard.ScoreTypeReps)
		a.mustPut(t, x, board, reps(5))
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		lockBoard(t, tx, board)
		limited, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if err := a.boards.DeleteResult(limited, x, board); err != nil {
			t.Errorf("delete behind a locked leaderboard: %v", err)
		}
	})

	t.Run("a type change while a result is removed", func(t *testing.T) {
		a := newArena(t, pool, "lbr-deltype", 1)
		block := a.blocks(t)[0]
		x := a.athlete(t, "x")
		board := a.board(t, block.ID, leaderboard.ScoreTypeReps)
		a.mustPut(t, x, board, reps(5))
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		mustExec(t, tx, `DELETE FROM mentorix.program_block_leaderboard_results WHERE program_block_leaderboard_id = $1`, board)
		// Until the delete commits the result counts, so the type stays.
		if _, err := a.set(block.ID, "Board", leaderboard.ScoreTypeCalories); !errors.Is(err, program.ErrLeaderboardHasResults) {
			t.Errorf("type change before the delete committed: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		a.mustSet(t, block.ID, "Board", leaderboard.ScoreTypeCalories)
	})

	t.Run("someone who takes no part never waits for the leaderboard", func(t *testing.T) {
		a := newArena(t, pool, "lbr-stranger", 1)
		board := a.board(t, a.blocks(t)[0].ID, leaderboard.ScoreTypeReps)
		stranger := newArena(t, pool, "lbr-stranger-other", 1).athlete(t, "s")
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		lockBoard(t, tx, board)
		limited, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		_, err = a.boards.PutResult(limited, stranger, board, leaderboard.ResultRequest{ProgramVersionID: uuid.New(), Score: reps(1)})
		if !errors.Is(err, leaderboard.ErrNotFound) {
			t.Errorf("PutResult = %v, want ErrNotFound without waiting", err)
		}
	})

	t.Run("the answer is built after the commit", func(t *testing.T) {
		a := newArena(t, pool, "lbr-after", 1)
		x := a.athlete(t, "x")
		board := a.board(t, a.blocks(t)[0].ID, leaderboard.ScoreTypeReps)
		version := a.version(t, x)

		hooked, tracer := newCommitHookPool(t, url)
		boards := leaderboard.NewService(hooked, arenaSecret)
		put := func(n int) (leaderboard.ResultResponse, error) {
			tracer.statements = nil
			return boards.PutResult(ctx, x, board, leaderboard.ResultRequest{ProgramVersionID: version, Score: reps(n)})
		}
		if _, err := put(5); err != nil {
			t.Fatalf("PutResult: %v", err)
		}
		commit := slices.IndexFunc(tracer.statements, func(s string) bool { return s == "commit" })
		exercises := slices.IndexFunc(tracer.statements, func(s string) bool { return strings.Contains(s, "ListLeaderboardBlockExercises") })
		if commit < 0 || exercises < commit {
			t.Errorf("the answer is read inside the write transaction: %q", tracer.statements)
		}

		// The athlete stops taking part between the commit and the read: the result is
		// stored, and the answer is the one of anybody who takes no part.
		tracer.afterCommit = func() {
			execSQL(t, pool, "block link", `UPDATE mentorix.trainer_clients SET status = 'blocked' WHERE client_user_id = $1`, x)
		}
		if _, err := put(9); !errors.Is(err, leaderboard.ErrNotFound) {
			t.Errorf("PutResult = %v, want ErrNotFound", err)
		}
		if n := countRows(t, pool, `SELECT count(*) FROM mentorix.program_block_leaderboard_results
			WHERE client_user_id = $1 AND reps = 9`, x); n != 1 {
			t.Errorf("stored results = %d, want the write kept", n)
		}
	})

	t.Run("version and time cap of the assigned version", func(t *testing.T) {
		a := newArena(t, pool, "lbr-cap", 1)
		block := a.blocks(t)[0]
		x := a.athlete(t, "x")
		execSQL(t, pool, "cap", `UPDATE mentorix.program_version_week_day_blocks SET time_cap_sec = 600 WHERE block_key = $1`, block.BlockKey)
		board := a.board(t, block.ID, leaderboard.ScoreTypeTime)
		sec := func(n int) leaderboard.Score { return leaderboard.Score{TimeSec: &n} }
		if _, err := a.put(x, board, uuid.New(), sec(100)); !errors.Is(err, leaderboard.ErrProgramChanged) {
			t.Errorf("another version: %v", err)
		}
		if _, err := a.put(x, board, a.version(t, x), sec(601)); !errors.Is(err, leaderboard.ErrInvalidScore) {
			t.Errorf("over the cap: %v", err)
		}
		if _, err := a.put(x, board, a.version(t, x), reps(1)); !errors.Is(err, leaderboard.ErrInvalidScore) {
			t.Errorf("wrong type: %v", err)
		}
		n := 142
		got := a.mustPut(t, x, board, leaderboard.Score{IsCapped: true, Reps: &n})
		if !got.MyResult.Score.IsCapped || *got.MyResult.Score.Reps != 142 {
			t.Errorf("capped = %+v", got.MyResult)
		}
	})

	// writing returns an op that enters a result on the version read now.
	writing := func(t *testing.T, a arena, client, board uuid.UUID, score leaderboard.Score) func() error {
		t.Helper()
		version := a.version(t, client)
		return func() error {
			_, err := a.put(client, board, version, score)
			return err
		}
	}

	t.Run("a type change or a switch-off while a result is written", func(t *testing.T) {
		a := newArena(t, pool, "lbr-type", 1)
		block := a.blocks(t)[0]
		x := a.athlete(t, "x")
		board := a.board(t, block.ID, leaderboard.ScoreTypeReps)

		err := afterBlocked(t, pool, func(tx pgx.Tx) {
			mustExec(t, tx, `UPDATE mentorix.program_block_leaderboards SET score_type = 'calories' WHERE id = $1`, board)
		}, writing(t, a, x, board, reps(5)))
		if !errors.Is(err, leaderboard.ErrInvalidScore) || resultCount(t, board) != 0 {
			t.Fatalf("after a type change: %v, %d rows", err, resultCount(t, board))
		}
		calories := 9
		err = afterBlocked(t, pool, func(tx pgx.Tx) {
			mustExec(t, tx, `UPDATE mentorix.program_block_leaderboards SET disabled_at = now() WHERE id = $1`, board)
		}, writing(t, a, x, board, leaderboard.Score{Calories: &calories}))
		if !errors.Is(err, leaderboard.ErrNotFound) || resultCount(t, board) != 0 {
			t.Fatalf("after a switch-off: %v, %d rows", err, resultCount(t, board))
		}

		// The other way round: the trainer waits for the writer and then sees the result.
		a.mustSet(t, block.ID, "Board", leaderboard.ScoreTypeReps)
		err = afterBlocked(t, pool, func(tx pgx.Tx) {
			mustExec(t, tx, `SELECT 1 FROM mentorix.program_block_leaderboards WHERE id = $1 FOR NO KEY UPDATE`, board)
			mustExec(t, tx, `INSERT INTO mentorix.program_block_leaderboard_results
				(program_block_leaderboard_id, client_user_id, reps, rank_value) VALUES ($1, $2, 1, -1)`, board, x)
		}, func() error {
			_, err := a.set(block.ID, "Board", leaderboard.ScoreTypeCalories)
			return err
		})
		if !errors.Is(err, program.ErrLeaderboardHasResults) {
			t.Errorf("type change behind a write: %v", err)
		}
	})

	t.Run("a sync or a reassignment while a result is written", func(t *testing.T) {
		a := newArena(t, pool, "lbr-sync", 1)
		x, y := a.athlete(t, "x"), a.athlete(t, "y")
		board := a.board(t, a.blocks(t)[0].ID, leaderboard.ScoreTypeReps)
		if _, err := createSingleBlockStore(ctx, a.store, a.trainer, a.programID, a.weekID, a.dayID,
			program.DayExerciseInput{ExerciseID: a.exerciseID}); err != nil {
			t.Fatalf("add block: %v", err)
		}
		a.publishUpdate(t)
		err := whileWaiting(t, board, writing(t, a, x, board, reps(5)), func() {
			if _, err := a.svc.SyncAssignments(ctx, a.trainer, a.programID, program.AssignmentSyncRequest{AllActive: ptrTo(true)}); err != nil {
				t.Errorf("sync: %v", err)
			}
		})
		if !errors.Is(err, leaderboard.ErrProgramChanged) || resultCount(t, board) != 0 {
			t.Fatalf("after a sync: %v, %d rows", err, resultCount(t, board))
		}

		second := newBoardProgramFor(t, a)
		err = whileWaiting(t, board, writing(t, a, y, board, reps(5)), func() { a.assign(t, y, second) })
		if !errors.Is(err, leaderboard.ErrNotFound) || resultCount(t, board) != 0 {
			t.Fatalf("after a reassignment: %v, %d rows", err, resultCount(t, board))
		}
	})

	t.Run("an account deletion while a result is written", func(t *testing.T) {
		a := newArena(t, pool, "lbr-del", 1)
		x, y := a.athlete(t, "x"), a.athlete(t, "y")
		board := a.board(t, a.blocks(t)[0].ID, leaderboard.ScoreTypeReps)
		accounts := auth.NewService(pool, arenaSecret, time.Minute, time.Hour)

		// The writer holds its user lock and waits for the leaderboard; the deletion
		// has to wait for the writer and then takes the result with it.
		write := writing(t, a, x, board, reps(5))
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		lockBoard(t, tx, board)
		written, deleted := make(chan error, 1), make(chan error, 1)
		go func() { written <- write() }()
		waitForLockWaiters(t, pool, 1)
		go func() { deleted <- accounts.DeleteAccount(ctx, x, auth.AppleProof{}) }()
		waitForLockWaiters(t, pool, 2)
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-written; err != nil {
			t.Errorf("write: %v", err)
		}
		if err := <-deleted; err != nil {
			t.Errorf("delete account: %v", err)
		}
		if resultCount(t, board) != 0 {
			t.Error("the result survived its author")
		}

		// The deletion goes first.
		err = afterBlocked(t, pool, func(tx pgx.Tx) {
			mustExec(t, tx, `SELECT 1 FROM mentorix.users WHERE id = $1 FOR UPDATE`, y)
			mustExec(t, tx, `DELETE FROM mentorix.program_assignments WHERE client_user_id = $1`, y)
			mustExec(t, tx, `DELETE FROM mentorix.trainer_clients WHERE client_user_id = $1`, y)
			mustExec(t, tx, `DELETE FROM mentorix.users WHERE id = $1`, y)
		}, writing(t, a, y, board, reps(5)))
		if !errors.Is(err, leaderboard.ErrNotFound) {
			t.Errorf("write after a deletion: %v", err)
		}
	})

	t.Run("several athletes at once", func(t *testing.T) {
		a := newArena(t, pool, "lbr-many", 1)
		board := a.board(t, a.blocks(t)[0].ID, leaderboard.ScoreTypeReps)
		clients := make([]uuid.UUID, 8)
		versions := make([]uuid.UUID, len(clients))
		for i := range clients {
			clients[i] = a.athlete(t, "m"+string(rune('a'+i)))
			versions[i] = a.version(t, clients[i])
		}
		for round := range 3 {
			var wg sync.WaitGroup
			errs := make([]error, len(clients))
			for i := range clients {
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, errs[i] = a.put(clients[i], board, versions[i], reps(10+i+round*(len(clients)-2*i)))
				}()
			}
			wg.Wait()
			if err := errors.Join(errs...); err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
		}
		if view := a.get(t, clients[0], board); view.SubmittedCount != len(clients) {
			t.Fatalf("submitted = %d", view.SubmittedCount)
		}

		// previous_rank is read under the lock: it counts what was committed meanwhile.
		solo := newArena(t, pool, "lbr-prev", 1)
		x, y := solo.athlete(t, "x"), solo.athlete(t, "y")
		id := solo.board(t, solo.blocks(t)[0].ID, leaderboard.ScoreTypeReps)
		solo.mustPut(t, x, id, reps(5))
		version := solo.version(t, x)
		var got leaderboard.ResultResponse
		err := afterBlocked(t, pool, func(tx pgx.Tx) {
			mustExec(t, tx, `SELECT 1 FROM mentorix.program_block_leaderboards WHERE id = $1 FOR NO KEY UPDATE`, id)
			mustExec(t, tx, `INSERT INTO mentorix.program_block_leaderboard_results
				(program_block_leaderboard_id, client_user_id, reps, rank_value) VALUES ($1, $2, 50, -50)`, id, y)
		}, func() error {
			var err error
			got, err = solo.put(x, id, version, reps(100))
			return err
		})
		if err != nil || got.PreviousRank == nil || *got.PreviousRank != 2 || got.MyResult.Rank == nil || *got.MyResult.Rank != 1 {
			raw, _ := json.Marshal(got)
			t.Errorf("previous_rank: %v %s", err, raw)
		}
	})
}
