package program

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"mentorix-backend/internal/db/sqlc"
	"mentorix-backend/internal/exercise"
)

type fakeRoleQuerier struct {
	isAdmin bool
	err     error
}

func (f *fakeRoleQuerier) UserHasAnyRole(context.Context, sqlc.UserHasAnyRoleParams) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	return f.isAdmin, nil
}

func testService(store programStore, roles *fakeRoleQuerier) *Service {
	if roles == nil {
		roles = &fakeRoleQuerier{isAdmin: true}
	}
	return &Service{store: store, roles: roles}
}

func TestWithQuotaChecker(t *testing.T) {
	svc := &Service{}
	WithQuotaChecker(nil)(svc)
	if svc.quota != nil {
		t.Fatal("expected nil quota")
	}
}

type fakeProgramStore struct {
	program      Program
	detail       Detail
	listResult   ListResult
	createDetail Detail
	assignment   *Assignment
	err          error
}

func (f *fakeProgramStore) SetBlockLeaderboard(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID, LeaderboardInput) (Detail, error) {
	return f.detail, f.err
}

func (f *fakeProgramStore) DisableBlockLeaderboard(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID) error {
	return f.err
}

func (f *fakeProgramStore) CreateDraft(context.Context, uuid.UUID) (Detail, error) {
	return f.createDetail, f.err
}

func (f *fakeProgramStore) List(context.Context, ListParams) (ListResult, error) {
	return f.listResult, f.err
}

func (f *fakeProgramStore) GetProgramRow(context.Context, uuid.UUID) (Program, error) {
	if f.program.ID != uuid.Nil {
		return f.program, nil
	}
	if f.err != nil {
		return Program{}, f.err
	}
	return f.program, nil
}

func (f *fakeProgramStore) GetDetail(context.Context, uuid.UUID) (Detail, error) {
	if f.detail.Program.ID != uuid.Nil {
		return f.detail, nil
	}
	if f.err != nil {
		return Detail{}, f.err
	}
	return f.detail, nil
}

func (f *fakeProgramStore) Update(context.Context, uuid.UUID, uuid.UUID, UpdateInput) (Detail, error) {
	return f.detail, f.err
}

func (f *fakeProgramStore) SetStatus(_ context.Context, _, _ uuid.UUID, status Status) (Detail, error) {
	if f.err != nil {
		return Detail{}, f.err
	}
	out := f.detail
	out.Program.Status = status
	return out, nil
}

func (f *fakeProgramStore) PublishFromDraft(_ context.Context, _, _ uuid.UUID, d Detail) (Detail, error) {
	if f.err != nil {
		return Detail{}, f.err
	}
	out := d
	out.Program.Status = StatusPublished
	out.HasUnpublishedChanges = false
	return out, nil
}

func (f *fakeProgramStore) Republish(context.Context, uuid.UUID, uuid.UUID) (Detail, error) {
	if f.err != nil {
		return Detail{}, f.err
	}
	out := f.detail
	out.Program.Status = StatusPublished
	return out, nil
}

func (f *fakeProgramStore) FreezePublishedVersion(_ context.Context, _, _ uuid.UUID, d Detail) (Detail, error) {
	if f.err != nil {
		return Detail{}, f.err
	}
	out := d
	out.HasUnpublishedChanges = false
	return out, nil
}

func (f *fakeProgramStore) RestoreWorkingTreeFromLatestVersion(_ context.Context, _, _ uuid.UUID) (Detail, error) {
	if f.err != nil {
		return Detail{}, f.err
	}
	out := f.detail
	out.HasUnpublishedChanges = false
	return out, nil
}

func (f *fakeProgramStore) DeleteWithAssignments(context.Context, uuid.UUID, uuid.UUID) error {
	return f.err
}

func (f *fakeProgramStore) AddWeek(context.Context, uuid.UUID, uuid.UUID) (Detail, error) {
	return f.detail, f.err
}

func (f *fakeProgramStore) DeleteWeek(context.Context, uuid.UUID, uuid.UUID) (Detail, error) {
	return f.detail, f.err
}

func (f *fakeProgramStore) AddDay(context.Context, uuid.UUID, uuid.UUID) (Detail, error) {
	return f.detail, f.err
}

func (f *fakeProgramStore) DeleteDay(context.Context, uuid.UUID, uuid.UUID, uuid.UUID) (Detail, error) {
	return f.detail, f.err
}

func (f *fakeProgramStore) CreateDayBlock(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID, CreateDayBlockInput) (Detail, error) {
	return f.detail, f.err
}

func (f *fakeProgramStore) UpdateBlockExercise(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID, DayExerciseInput) (Detail, error) {
	return f.detail, f.err
}

func (f *fakeProgramStore) DeleteBlockExercise(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID) (Detail, error) {
	return f.detail, f.err
}

func (f *fakeProgramStore) ReorderWeeks(context.Context, uuid.UUID, []uuid.UUID) (Detail, error) {
	return f.detail, f.err
}

func (f *fakeProgramStore) ReorderDays(context.Context, uuid.UUID, uuid.UUID, []uuid.UUID) (Detail, error) {
	return f.detail, f.err
}

func (f *fakeProgramStore) AddBlockExercise(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID, DayExerciseInput) (Detail, error) {
	return f.detail, f.err
}

func (f *fakeProgramStore) PatchDayBlock(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID, BlockPatchInput) (Detail, error) {
	return f.detail, f.err
}

func (f *fakeProgramStore) MergeDayBlocks(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID, []uuid.UUID) (Detail, error) {
	return f.detail, f.err
}

func (f *fakeProgramStore) UngroupDayBlock(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID) (Detail, error) {
	return f.detail, f.err
}

func (f *fakeProgramStore) MoveDayBlock(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID, int) (Detail, error) {
	return f.detail, f.err
}

func (f *fakeProgramStore) ExtractBlockExercise(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID, int) (Detail, error) {
	return f.detail, f.err
}

func (f *fakeProgramStore) DuplicateBlockExercise(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID) (Detail, error) {
	return f.detail, f.err
}

func (f *fakeProgramStore) CopyDayBlock(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID) (Detail, error) {
	return f.detail, f.err
}

func (f *fakeProgramStore) MoveExerciseToBlock(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID) (Detail, error) {
	return f.detail, f.err
}

func (f *fakeProgramStore) DeleteDayBlock(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID) (Detail, error) {
	return f.detail, f.err
}

func (f *fakeProgramStore) ReorderDayBlocks(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID, []uuid.UUID) (Detail, error) {
	return f.detail, f.err
}

func (f *fakeProgramStore) ReorderBlockExercises(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID, []uuid.UUID) (Detail, error) {
	return f.detail, f.err
}

func (f *fakeProgramStore) TrainerIDForUser(context.Context, uuid.UUID) (uuid.UUID, error) {
	return uuid.New(), f.err
}

func (f *fakeProgramStore) GetClientProgramAssignment(context.Context, uuid.UUID, uuid.UUID) (*Assignment, error) {
	if f.assignment != nil {
		return f.assignment, nil
	}
	return nil, f.err
}

func (f *fakeProgramStore) SetClientProgramAssignment(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, *uuid.UUID) (*Assignment, error) {
	return nil, f.err
}

func (f *fakeProgramStore) validateProgramForAssignment(context.Context, uuid.UUID, uuid.UUID) error {
	return nil
}

func (f *fakeProgramStore) ListProgramAssignments(context.Context, uuid.UUID) (AssignmentListResult, error) {
	return AssignmentListResult{}, f.err
}

func (f *fakeProgramStore) SyncProgramAssignments(context.Context, uuid.UUID, uuid.UUID, AssignmentSyncRequest) (AssignmentSyncResult, error) {
	return AssignmentSyncResult{}, f.err
}

func (f *fakeProgramStore) ListProgramVersions(context.Context, uuid.UUID) (VersionListResult, error) {
	return VersionListResult{}, f.err
}

func (f *fakeProgramStore) DeleteProgramVersion(context.Context, uuid.UUID, uuid.UUID) error {
	return f.err
}

func (f *fakeProgramStore) CleanupProgramVersions(context.Context, uuid.UUID) (VersionCleanupResult, error) {
	return VersionCleanupResult{}, f.err
}

func (f *fakeProgramStore) GetVersionDetail(context.Context, uuid.UUID) (Detail, error) {
	if f.detail.Program.ID != uuid.Nil {
		return f.detail, nil
	}
	return Detail{}, f.err
}

func (f *fakeProgramStore) GetVersionDetailForClient(context.Context, uuid.UUID, uuid.UUID) (Detail, error) {
	if f.detail.Program.ID != uuid.Nil {
		return f.detail, nil
	}
	return Detail{}, f.err
}

func (f *fakeProgramStore) SetBlockClients(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID, []uuid.UUID) (Detail, error) {
	return f.detail, f.err
}

type capturingStore struct {
	fakeProgramStore
	lastParams ListParams
}

func (c *capturingStore) List(_ context.Context, params ListParams) (ListResult, error) {
	c.lastParams = params
	return ListResult{Items: []Program{}}, nil
}

func TestService_List_setsCreatedByForTrainer(t *testing.T) {
	trainerID := uuid.New()
	store := &capturingStore{}
	svc := testService(store, &fakeRoleQuerier{isAdmin: false})

	if _, err := svc.List(context.Background(), trainerID, ListParams{}); err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if store.lastParams.CreatedBy == nil || *store.lastParams.CreatedBy != trainerID {
		t.Fatalf("CreatedBy = %v, want %v", store.lastParams.CreatedBy, trainerID)
	}
}

func TestService_Get_forbiddenForOtherTrainer(t *testing.T) {
	ownerID := uuid.New()
	otherID := uuid.New()
	svc := testService(&fakeProgramStore{
		program: Program{CreatedBy: ownerID},
	}, &fakeRoleQuerier{isAdmin: false})

	_, err := svc.Get(context.Background(), otherID, uuid.New())
	if err != ErrForbidden {
		t.Fatalf("Get() error = %v, want ErrForbidden", err)
	}
}

func publishableWeek(dayExercises []DayExercise) Week {
	return Week{
		WeekNumber: 1,
		SortOrder:  1,
		Days: []Day{{
			DayNumber: 1,
			SortOrder: 1,
			Blocks: []DayBlock{{
				BlockType: BlockTypeSingle,
				Exercises: dayExercises,
			}},
		}},
	}
}

func TestService_Publish_invalidTransitionFromPublished(t *testing.T) {
	userID := uuid.New()
	programID := uuid.New()
	category := CategoryMuscleGain
	difficulty := exercise.DifficultyBeginner
	sets := "3"
	reps := "10"

	svc := testService(&fakeProgramStore{
		program: Program{ID: programID, CreatedBy: userID, Status: StatusPublished},
		detail: Detail{
			Program: Program{ID: programID, CreatedBy: userID, Status: StatusPublished, Name: "Program", Category: &category, Difficulty: &difficulty},
			Weeks: []Week{publishableWeek([]DayExercise{{
				ExerciseID: uuid.New(),
				Sets:       &sets,
				Reps:       &reps,
			}})},
		},
	}, nil)

	_, err := svc.Publish(context.Background(), userID, programID)
	if err != ErrInvalidStatusTransition {
		t.Fatalf("Publish() error = %v, want ErrInvalidStatusTransition", err)
	}
}

func TestService_Publish_validationError(t *testing.T) {
	userID := uuid.New()
	programID := uuid.New()
	svc := testService(&fakeProgramStore{
		program: Program{ID: programID, CreatedBy: userID, Status: StatusDraft},
		detail: Detail{
			Program: Program{ID: programID, CreatedBy: userID, Status: StatusDraft},
			Weeks:   []Week{publishableWeek([]DayExercise{})},
		},
	}, nil)

	_, err := svc.Publish(context.Background(), userID, programID)
	if err == nil || err == ErrInvalidStatusTransition {
		t.Fatalf("Publish() error = %v, want validation error", err)
	}
}

func TestService_Delete_idempotentWhenAlreadyDeleted(t *testing.T) {
	userID := uuid.New()
	programID := uuid.New()
	deleted := time.Now().UTC()
	svc := testService(&fakeProgramStore{
		program: Program{ID: programID, CreatedBy: userID, DeletedAt: &deleted},
	}, nil)

	if err := svc.Delete(context.Background(), userID, programID); err != nil {
		t.Fatalf("Delete() error = %v, want nil", err)
	}
}

func TestService_GetVersionDetail(t *testing.T) {
	versionID := uuid.New()
	detail := Detail{Program: Program{ID: uuid.New(), Name: "Plan"}}
	svc := testService(&fakeProgramStore{detail: detail}, nil)
	got, err := svc.GetVersionDetail(context.Background(), versionID)
	if err != nil || got.Name != "Plan" {
		t.Fatalf("GetVersionDetail() = %+v, %v", got, err)
	}
}

func TestService_GetAssignmentByTrainerID(t *testing.T) {
	trainerID := uuid.New()
	clientID := uuid.New()
	assign := &Assignment{TrainerID: trainerID, ClientUserID: clientID}
	store := &fakeProgramStore{}
	svc := testService(store, nil)
	store.assignment = assign
	got, err := svc.GetAssignmentByTrainerID(context.Background(), trainerID, clientID)
	if err != nil || got != assign {
		t.Fatalf("GetAssignmentByTrainerID() = %+v, %v", got, err)
	}
}

type deleteCountingStore struct {
	fakeProgramStore
	deleteCalls  int
	cleanupCalls int
}

func (s *deleteCountingStore) DeleteWithAssignments(context.Context, uuid.UUID, uuid.UUID) error {
	s.deleteCalls++
	return s.err
}

func (s *deleteCountingStore) CleanupProgramVersions(context.Context, uuid.UUID) (VersionCleanupResult, error) {
	s.cleanupCalls++
	return VersionCleanupResult{}, nil
}

func TestService_Delete_isOneStoreCall(t *testing.T) {
	userID := uuid.New()
	programID := uuid.New()
	published := Program{ID: programID, CreatedBy: userID, Status: StatusPublished}

	t.Run("failure is returned and nothing else runs", func(t *testing.T) {
		want := errors.New("tx failed")
		store := &deleteCountingStore{fakeProgramStore: fakeProgramStore{program: published, err: want}}

		err := testService(store, nil).Delete(context.Background(), userID, programID)
		if !errors.Is(err, want) {
			t.Fatalf("Delete() error = %v, want %v", err, want)
		}
		if store.deleteCalls != 1 || store.cleanupCalls != 0 {
			t.Fatalf("calls: delete=%d cleanup=%d, want 1 and 0", store.deleteCalls, store.cleanupCalls)
		}
	})

	t.Run("success is one call and no separate cleanup", func(t *testing.T) {
		store := &deleteCountingStore{fakeProgramStore: fakeProgramStore{program: published}}
		if err := testService(store, nil).Delete(context.Background(), userID, programID); err != nil {
			t.Fatalf("Delete() error = %v", err)
		}
		if store.deleteCalls != 1 || store.cleanupCalls != 0 {
			t.Fatalf("calls: delete=%d cleanup=%d, want 1 and 0", store.deleteCalls, store.cleanupCalls)
		}
	})
}
