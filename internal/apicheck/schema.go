package apicheck

import (
	"fmt"
	"reflect"
	"strings"

	"mentorix-backend/internal/admin"
	"mentorix-backend/internal/analytics"
	"mentorix-backend/internal/appconfig"
	"mentorix-backend/internal/auth"
	"mentorix-backend/internal/avatarhttp"
	"mentorix-backend/internal/clientcompletion"
	"mentorix-backend/internal/clienthealth"
	"mentorix-backend/internal/clientsticker"
	"mentorix-backend/internal/exercise"
	"mentorix-backend/internal/health"
	httpx "mentorix-backend/internal/http"
	"mentorix-backend/internal/leaderboard"
	"mentorix-backend/internal/notification"
	"mentorix-backend/internal/program"
	"mentorix-backend/internal/subscription"
	"mentorix-backend/internal/trainerclient"
	"mentorix-backend/internal/workoutcomment"
)

type schemaBinding struct {
	name string
	typ  reflect.Type
}

func schemaBindings() []schemaBinding {
	return []schemaBinding{
		{name: "ErrorResponse", typ: reflect.TypeOf(httpx.ErrorBody{})},
		{name: "QuotaExceededError", typ: reflect.TypeOf(subscription.QuotaErrorBody{})},
		{name: "HealthStatus", typ: reflect.TypeOf(health.LivenessResponse{})},
		{name: "ReadyResponse", typ: reflect.TypeOf(health.ReadyResponse{})},
		{name: "AppConfig", typ: reflect.TypeOf(appconfig.Response{})},
		{name: "AppConfigMinSupportedVersion", typ: reflect.TypeOf(appconfig.MinSupportedVersion{})},
		{name: "AppConfigFlags", typ: reflect.TypeOf(appconfig.Flags{})},
		{name: "IDTokenRequest", typ: reflect.TypeOf(auth.IDTokenRequest{})},
		{name: "AppleSignInRequest", typ: reflect.TypeOf(auth.AppleSignInRequest{})},
		{name: "DeleteAccountRequest", typ: reflect.TypeOf(auth.DeleteAccountRequest{})},
		{name: "TrainerActivationRequest", typ: reflect.TypeOf(auth.TrainerActivationRequest{})},
		{name: "TelegramLinkRequest", typ: reflect.TypeOf(auth.TelegramLinkRequest{})},
		{name: "RefreshRequest", typ: reflect.TypeOf(auth.RefreshRequest{})},
		{name: "MePatchRequest", typ: reflect.TypeOf(auth.MePatchRequest{})},
		{name: "TokenResponse", typ: reflect.TypeOf(auth.TokenResponse{})},
		{name: "MeResponse", typ: reflect.TypeOf(auth.MeResponse{})},
		{name: "ExerciseListResponse", typ: reflect.TypeOf(exercise.ListResult{})},
		{name: "ExerciseDeleteRequest", typ: reflect.TypeOf(exercise.DeleteRequest{})},
		{name: "ExerciseDeleteResponse", typ: reflect.TypeOf(exercise.DeleteResult{})},
		{name: "Pagination", typ: reflect.TypeOf(exercise.Pagination{})},
		{name: "Exercise", typ: reflect.TypeOf(exercise.Exercise{})},
		{name: "ExerciseUpsert", typ: reflect.TypeOf(exercise.UpsertRequest{})},
		{name: "Program", typ: reflect.TypeOf(program.Program{})},
		{name: "ProgramWeek", typ: reflect.TypeOf(program.Week{})},
		{name: "ProgramDayExercise", typ: reflect.TypeOf(program.DayExercise{})},
		{name: "ProgramDayBlock", typ: reflect.TypeOf(program.DayBlock{})},
		{name: "ProgramDay", typ: reflect.TypeOf(program.Day{})},
		{name: "ProgramDetail", typ: reflect.TypeOf(program.Detail{})},
		{name: "ProgramListResponse", typ: reflect.TypeOf(program.ListResult{})},
		{name: "ProgramPatch", typ: reflect.TypeOf(program.PatchRequest{})},
		{name: "ProgramWeeksReorder", typ: reflect.TypeOf(program.WeeksReorderRequest{})},
		{name: "ProgramDaysReorder", typ: reflect.TypeOf(program.DaysReorderRequest{})},
		{name: "ProgramDayBlockCreate", typ: reflect.TypeOf(program.DayBlockCreateRequest{})},
		{name: "ProgramDayBlocksReorder", typ: reflect.TypeOf(program.DayBlocksReorderRequest{})},
		{name: "ProgramBlockExercisesReorder", typ: reflect.TypeOf(program.BlockExercisesReorderRequest{})},
		{name: "ProgramDayBlocksMerge", typ: reflect.TypeOf(program.DayBlocksMergeRequest{})},
		{name: "ProgramDayBlockPatch", typ: reflect.TypeOf(program.DayBlockPatchRequest{})},
		{name: "ProgramDayBlockMove", typ: reflect.TypeOf(program.DayBlockMoveRequest{})},
		{name: "ProgramDayBlockCopy", typ: reflect.TypeOf(program.DayBlockCopyRequest{})},
		{name: "ProgramBlockClientsSet", typ: reflect.TypeOf(program.BlockClientsSetRequest{})},
		{name: "ClientBlockLeaderboard", typ: reflect.TypeOf(leaderboard.BlockRef{})},
		{name: "LeaderboardScore", typ: reflect.TypeOf(leaderboard.Score{})},
		{name: "LeaderboardResultHidden", typ: reflect.TypeOf(leaderboard.Hidden{})},
		{name: "LeaderboardAvatar", typ: reflect.TypeOf(leaderboard.Avatar{})},
		{name: "LeaderboardTopEntry", typ: reflect.TypeOf(leaderboard.TopEntry{})},
		{name: "ClientLeaderboardListItem", typ: reflect.TypeOf(leaderboard.ListItem{})},
		{name: "ClientLeaderboardList", typ: reflect.TypeOf(leaderboard.ListResponse{})},
		{name: "LeaderboardBlock", typ: reflect.TypeOf(leaderboard.Block{})},
		{name: "ClientProgramExercise", typ: reflect.TypeOf(leaderboard.BlockExercise{})},
		{name: "ClientLeaderboardMyResult", typ: reflect.TypeOf(leaderboard.MyResult{})},
		{name: "ClientLeaderboardEntry", typ: reflect.TypeOf(leaderboard.Entry{})},
		{name: "ClientLeaderboard", typ: reflect.TypeOf(leaderboard.Ranking{})},
		{name: "ClientLeaderboardReaction", typ: reflect.TypeOf(leaderboard.ReactionState{})},
		{name: "ClientLeaderboardResultResponse", typ: reflect.TypeOf(leaderboard.ResultResponse{})},
		{name: "ClientLeaderboardResultRequest", typ: reflect.TypeOf(leaderboard.ResultRequest{})},
		{name: "TrainerLeaderboardItem", typ: reflect.TypeOf(leaderboard.TrainerListItem{})},
		{name: "TrainerLeaderboardList", typ: reflect.TypeOf(leaderboard.TrainerListResponse{})},
		{name: "TrainerLeaderboardEntry", typ: reflect.TypeOf(leaderboard.TrainerEntry{})},
		{name: "TrainerLeaderboardAthlete", typ: reflect.TypeOf(leaderboard.Athlete{})},
		{name: "TrainerLeaderboard", typ: reflect.TypeOf(leaderboard.TrainerRanking{})},
		{name: "LeaderboardHideRequest", typ: reflect.TypeOf(leaderboard.HideRequest{})},
		{name: "LeaderboardReportRequest", typ: reflect.TypeOf(leaderboard.ReportRequest{})},
		{name: "LeaderboardReport", typ: reflect.TypeOf(leaderboard.OwnReport{})},
		{name: "LeaderboardPerson", typ: reflect.TypeOf(leaderboard.Person{})},
		{name: "TrainerLeaderboardReport", typ: reflect.TypeOf(leaderboard.TrainerReport{})},
		{name: "AdminLeaderboardReportList", typ: reflect.TypeOf(leaderboard.AdminReportList{})},
		{name: "AdminLeaderboardReport", typ: reflect.TypeOf(leaderboard.AdminReport{})},
		{name: "AdminLeaderboardReportResult", typ: reflect.TypeOf(leaderboard.AdminReportResult{})},
		{name: "AdminLeaderboardReportBoard", typ: reflect.TypeOf(leaderboard.AdminReportLeaderboard{})},
		{name: "AdminLeaderboardReportProgram", typ: reflect.TypeOf(leaderboard.AdminReportProgram{})},
		{name: "AdminLeaderboardReportResolveRequest", typ: reflect.TypeOf(leaderboard.AdminResolveRequest{})},
		{name: "ProgramBlockLeaderboard", typ: reflect.TypeOf(program.BlockLeaderboard{})},
		{name: "ProgramBlockLeaderboardSet", typ: reflect.TypeOf(program.BlockLeaderboardSetRequest{})},
		{name: "ProgramBlockExerciseExtract", typ: reflect.TypeOf(program.BlockExerciseExtractRequest{})},
		{name: "ProgramExerciseMove", typ: reflect.TypeOf(program.ExerciseMoveRequest{})},
		{name: "ProgramDayExerciseUpsert", typ: reflect.TypeOf(program.DayExerciseUpsertRequest{})},
		{name: "ProgramAssignment", typ: reflect.TypeOf(program.Assignment{})},
		{name: "ProgramAssignmentListResponse", typ: reflect.TypeOf(program.AssignmentListResult{})},
		{name: "BulkSetClientProgramAssignmentRequest", typ: reflect.TypeOf(program.BulkSetClientProgramAssignmentRequest{})},
		{name: "BulkClientProgramAssignmentSkipped", typ: reflect.TypeOf(program.BulkAssignmentSkipped{})},
		{name: "BulkClientProgramAssignmentResponse", typ: reflect.TypeOf(program.BulkAssignmentResult{})},
		{name: "ProgramAssignmentSyncRequest", typ: reflect.TypeOf(program.AssignmentSyncRequest{})},
		{name: "ProgramAssignmentSyncSkipped", typ: reflect.TypeOf(program.AssignmentSyncSkipped{})},
		{name: "ProgramAssignmentSyncResponse", typ: reflect.TypeOf(program.AssignmentSyncResult{})},
		{name: "ProgramVersionSummary", typ: reflect.TypeOf(program.VersionSummary{})},
		{name: "ProgramVersionListResponse", typ: reflect.TypeOf(program.VersionListResult{})},
		{name: "ProgramVersionCleanupSkipped", typ: reflect.TypeOf(program.VersionCleanupSkipped{})},
		{name: "ProgramVersionCleanupResponse", typ: reflect.TypeOf(program.VersionCleanupResult{})},
		{name: "TrainerInvite", typ: reflect.TypeOf(trainerclient.Invite{})},
		{name: "ClientAcceptInviteRequest", typ: reflect.TypeOf(trainerclient.ClientAcceptInviteRequest{})},
		{name: "ClientAcceptInviteResponse", typ: reflect.TypeOf(trainerclient.ClientAcceptInviteResponse{})},
		{name: "ClientTrainer", typ: reflect.TypeOf(trainerclient.ClientTrainer{})},
		{name: "ClientTrainerListResponse", typ: reflect.TypeOf(trainerclient.ClientTrainerList{})},
		{name: "ClientSharingRequest", typ: reflect.TypeOf(trainerclient.SharingRequest{})},
		{name: "ClientSharingResponse", typ: reflect.TypeOf(trainerclient.SharingResponse{})},
		{name: "ClientAvatarResponse", typ: reflect.TypeOf(avatarhttp.UploadResponse{})},
		{name: "ClientTrainerNextDay", typ: reflect.TypeOf(trainerclient.ClientTrainerNextDay{})},
		{name: "ClientTrainerProgramSummary", typ: reflect.TypeOf(trainerclient.ClientTrainerProgramSummary{})},
		{name: "ClientProgramAssignment", typ: reflect.TypeOf(trainerclient.ClientProgramAssignment{})},
		{name: "ClientProgram", typ: reflect.TypeOf(trainerclient.ClientProgram{})},
		{name: "ClientProgramWeek", typ: reflect.TypeOf(trainerclient.ClientProgramWeek{})},
		{name: "ClientProgramDay", typ: reflect.TypeOf(trainerclient.ClientProgramDay{})},
		{name: "ClientProgramBlock", typ: reflect.TypeOf(trainerclient.ClientProgramBlock{})},
		{name: "ClientProgramExercise", typ: reflect.TypeOf(trainerclient.ClientProgramExercise{})},
		{name: "ClientCompletedDay", typ: reflect.TypeOf(trainerclient.ClientCompletedDay{})},
		{name: "ClientProgramResponse", typ: reflect.TypeOf(trainerclient.ClientProgramResponse{})},
		{name: "ClientCompletionRequest", typ: reflect.TypeOf(trainerclient.ClientCompletionRequest{})},
		{name: "ClientCompletionResponse", typ: reflect.TypeOf(trainerclient.ClientCompletionResponse{})},
		{name: "TrainerClientProgramSummary", typ: reflect.TypeOf(trainerclient.ClientProgramSummary{})},
		{name: "TrainerClient", typ: reflect.TypeOf(trainerclient.Client{})},
		{name: "TrainerClientListResponse", typ: reflect.TypeOf(trainerclient.ClientListResult{})},
		{name: "ClientAnalytics", typ: reflect.TypeOf(analytics.ClientAnalytics{})},
		{name: "AnalyticsClientInfo", typ: reflect.TypeOf(analytics.ClientInfo{})},
		{name: "ClientSelfAnalytics", typ: reflect.TypeOf(analytics.ClientSelfAnalytics{})},
		{name: "ClientSelfInfo", typ: reflect.TypeOf(analytics.ClientSelfInfo{})},
		{name: "ClientSelfTrainer", typ: reflect.TypeOf(analytics.ClientSelfTrainer{})},
		{name: "AnalyticsAssignment", typ: reflect.TypeOf(analytics.AssignmentAnalytics{})},
		{name: "AnalyticsProgress", typ: reflect.TypeOf(analytics.Progress{})},
		{name: "AnalyticsWeekProgress", typ: reflect.TypeOf(analytics.WeekProgress{})},
		{name: "AnalyticsActivity", typ: reflect.TypeOf(analytics.ActivityStats{})},
		{name: "AnalyticsProgramActivity", typ: reflect.TypeOf(analytics.ProgramActivity{})},
		{name: "ClientCompletionsResponse", typ: reflect.TypeOf(analytics.CompletionsResult{})},
		{name: "ClientCompletionItem", typ: reflect.TypeOf(analytics.CompletionItem{})},
		{name: "ClientCompletion", typ: reflect.TypeOf(clientcompletion.Item{})},
		{name: "ClientCompletionList", typ: reflect.TypeOf(clientcompletion.ListResponse{})},
		{name: "ClientCompletionTrainerComment", typ: reflect.TypeOf(clientcompletion.TrainerComment{})},
		{name: "ClientLeaderboardResult", typ: reflect.TypeOf(clientcompletion.LeaderboardResult{})},
		{name: "ClientSticker", typ: reflect.TypeOf(clientsticker.Sticker{})},
		{name: "ClientStickerPut", typ: reflect.TypeOf(clientsticker.PutRequest{})},
		{name: "ClientStickerList", typ: reflect.TypeOf(clientsticker.ListResponse{})},
		{name: "ClientHealthPut", typ: reflect.TypeOf(clienthealth.PutRequest{})},
		{name: "ClientHealthDayPut", typ: reflect.TypeOf(clienthealth.PutDay{})},
		{name: "ClientHealthDay", typ: reflect.TypeOf(clienthealth.Day{})},
		{name: "ClientHealthList", typ: reflect.TypeOf(clienthealth.ListResponse{})},
		{name: "NotificationSettings", typ: reflect.TypeOf(notification.Settings{})},
		{name: "NotificationSettingsPut", typ: reflect.TypeOf(notification.SettingsRequest{})},
		{name: "PushDevicePut", typ: reflect.TypeOf(notification.DeviceRequest{})},
		{name: "CompletionComment", typ: reflect.TypeOf(workoutcomment.Comment{})},
		{name: "GrantPlanRequest", typ: reflect.TypeOf(admin.GrantPlanRequest{})},
		{name: "CreateCompletionCommentRequest", typ: reflect.TypeOf(workoutcomment.CreateCompletionCommentRequest{})},
		{name: "ProgramsAnalyticsResponse", typ: reflect.TypeOf(analytics.ProgramsAnalyticsResult{})},
		{name: "ProgramAnalyticsItem", typ: reflect.TypeOf(analytics.ProgramAnalyticsItem{})},
		{name: "ProgramAnalytics", typ: reflect.TypeOf(analytics.ProgramAnalytics{})},
		{name: "ProgramAnalyticsHeader", typ: reflect.TypeOf(analytics.ProgramHeader{})},
		{name: "ProgramAnalyticsSummary", typ: reflect.TypeOf(analytics.ProgramSummary{})},
		{name: "ProgramAnalyticsClient", typ: reflect.TypeOf(analytics.ProgramClient{})},
		{name: "ProgramAnalyticsWeek", typ: reflect.TypeOf(analytics.ProgramWeekStats{})},
		{name: "ProgramWeekResults", typ: reflect.TypeOf(analytics.ProgramWeekResults{})},
		{name: "ProgramWeekDayColumn", typ: reflect.TypeOf(analytics.ProgramWeekDayColumn{})},
		{name: "ProgramWeekMatrixSummary", typ: reflect.TypeOf(analytics.ProgramWeekMatrixSummary{})},
		{name: "ProgramWeekMatrixClient", typ: reflect.TypeOf(analytics.ProgramWeekMatrixClient{})},
		{name: "ProgramWeekMatrixCell", typ: reflect.TypeOf(analytics.ProgramWeekMatrixCell{})},
	}
}

func jsonFieldNames(t reflect.Type) map[string]struct{} {
	out := make(map[string]struct{})
	collectJSONFields(t, out)
	return out
}

func collectJSONFields(t reflect.Type, out map[string]struct{}) {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.Anonymous {
			collectJSONFields(f.Type, out)
			continue
		}
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "" || tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if name == "" || name == "-" {
			continue
		}
		out[name] = struct{}{}
	}
}

func comparePropertySets(schemaName string, openapi, goFields map[string]struct{}) error {
	var missingInGo, missingInOpenAPI []string
	for k := range openapi {
		if _, ok := goFields[k]; !ok {
			missingInGo = append(missingInGo, k)
		}
	}
	for k := range goFields {
		if _, ok := openapi[k]; !ok {
			missingInOpenAPI = append(missingInOpenAPI, k)
		}
	}
	if len(missingInGo) == 0 && len(missingInOpenAPI) == 0 {
		return nil
	}
	return fmt.Errorf("schema %s: openapi-only %v; go-only %v", schemaName, missingInGo, missingInOpenAPI)
}

type enumBinding struct {
	name   string
	values []string
}

func enumBindings() []enumBinding {
	return []enumBinding{
		{name: "MuscleGroup", values: []string{
			string(exercise.MuscleGroupCompound), string(exercise.MuscleGroupChest), string(exercise.MuscleGroupBack),
			string(exercise.MuscleGroupLegs), string(exercise.MuscleGroupShoulders), string(exercise.MuscleGroupArms),
			string(exercise.MuscleGroupCore), string(exercise.MuscleGroupFullBody),
		}},
		{name: "ExerciseType", values: []string{
			string(exercise.ExerciseTypeStrength), string(exercise.ExerciseTypeCardio), string(exercise.ExerciseTypeMixedModal),
			string(exercise.ExerciseTypeIntervals), string(exercise.ExerciseTypeStretching), string(exercise.ExerciseTypeMetcon),
			string(exercise.ExerciseTypeSkillWork), string(exercise.ExerciseTypeAccessory),
		}},
		{name: "Equipment", values: []string{
			string(exercise.EquipmentBarbell), string(exercise.EquipmentDumbbells), string(exercise.EquipmentKettlebell),
			string(exercise.EquipmentPullUpBar), string(exercise.EquipmentSquatRack), string(exercise.EquipmentRowingMachine),
			string(exercise.EquipmentAssaultBike), string(exercise.EquipmentBikeErg), string(exercise.EquipmentSkiErg),
			string(exercise.EquipmentJumpRope), string(exercise.EquipmentPlyoBox),
			string(exercise.EquipmentMedicineBall), string(exercise.EquipmentWallBall), string(exercise.EquipmentResistanceBands),
			string(exercise.EquipmentBattleRopes), string(exercise.EquipmentGymnasticRings), string(exercise.EquipmentSandbag),
			string(exercise.EquipmentSled), string(exercise.EquipmentWeightPlates),
		}},
		{name: "Difficulty", values: []string{
			string(exercise.DifficultyBeginner), string(exercise.DifficultyIntermediate),
			string(exercise.DifficultyAdvanced), string(exercise.DifficultyExpert),
		}},
		{name: "LeaderboardScoreType", values: []string{
			string(leaderboard.ScoreTypeTime), string(leaderboard.ScoreTypeRoundsReps), string(leaderboard.ScoreTypeReps),
			string(leaderboard.ScoreTypeLoadKg), string(leaderboard.ScoreTypeDistanceM), string(leaderboard.ScoreTypeCalories),
		}},
		{name: "LeaderboardMyStatus", values: []string{
			string(leaderboard.MyStatusNotSubmitted), string(leaderboard.MyStatusSubmitted), string(leaderboard.MyStatusHidden),
		}},
		{name: "LeaderboardReportReason", values: []string{
			string(leaderboard.ReportReasonInappropriateName), string(leaderboard.ReportReasonInappropriateAvatar),
			string(leaderboard.ReportReasonFakeResult), string(leaderboard.ReportReasonOther),
		}},
		{name: "AdminLeaderboardReportAction", values: []string{
			string(leaderboard.ActionDismiss), string(leaderboard.ActionHideResult), string(leaderboard.ActionRemoveAvatar),
		}},
		{name: "ProgramStatus", values: []string{
			string(program.StatusDraft), string(program.StatusPublished), string(program.StatusArchived),
		}},
		{name: "ProgramCategory", values: []string{
			string(program.CategoryWeightLoss), string(program.CategoryMuscleGain), string(program.CategoryRehabilitation),
			string(program.CategoryEndurance), string(program.CategoryFunctional),
		}},
		{name: "ProgramAssignmentStatus", values: []string{
			string(program.AssignmentStatusActive), string(program.AssignmentStatusCompleted), string(program.AssignmentStatusCancelled),
		}},
		{name: "ProgramBlockType", values: []string{
			string(program.BlockTypeSingle), string(program.BlockTypeEMOM), string(program.BlockTypeAMRAP),
			string(program.BlockTypeForTime), string(program.BlockTypeIntervals), string(program.BlockTypeChipper),
			string(program.BlockTypeSuperset), string(program.BlockTypeSkillWork), string(program.BlockTypeStrength),
			string(program.BlockTypeConditioning), string(program.BlockTypeGymnastics), string(program.BlockTypeWeightlifting),
			string(program.BlockTypeNote),
		}},
		{name: "StickerIcon", values: clientsticker.Icons},
		{name: "StickerColor", values: clientsticker.Colors},
		{name: "HealthSource", values: clienthealth.Sources},
		{name: "PlanCode", values: []string{
			string(subscription.PlanFree), string(subscription.PlanAdvance), string(subscription.PlanElite),
		}},
	}
}

func compareEnumSets(name string, openapi, goVals []string) error {
	openSet := make(map[string]struct{}, len(openapi))
	for _, v := range openapi {
		openSet[v] = struct{}{}
	}
	goSet := make(map[string]struct{}, len(goVals))
	for _, v := range goVals {
		goSet[v] = struct{}{}
	}
	var missingInGo, missingInOpenAPI []string
	for v := range openSet {
		if _, ok := goSet[v]; !ok {
			missingInGo = append(missingInGo, v)
		}
	}
	for v := range goSet {
		if _, ok := openSet[v]; !ok {
			missingInOpenAPI = append(missingInOpenAPI, v)
		}
	}
	if len(missingInGo) == 0 && len(missingInOpenAPI) == 0 {
		return nil
	}
	return fmt.Errorf("enum %s: openapi-only %v; go-only %v", name, missingInGo, missingInOpenAPI)
}
