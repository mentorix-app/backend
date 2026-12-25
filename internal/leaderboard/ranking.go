package leaderboard

import (
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"
)

const (
	topSize    = 3
	teaserSize = 5
)

// avatarFunc builds the photo link of a user, nil without a photo.
type avatarFunc func(userID uuid.UUID, filePath, etag string) *string

func (f avatarFunc) of(s standing) *string { return f(s.UserID, s.AvatarFilePath, s.AvatarEtag) }

// find returns the row of one athlete.
func find(rows []standing, userID uuid.UUID) (standing, bool) {
	i := slices.IndexFunc(rows, func(s standing) bool { return s.UserID == userID })
	if i < 0 {
		return standing{}, false
	}
	return rows[i], true
}

// ranked returns the rows with a visible result, in the ranking order they came in.
func ranked(rows []standing) []standing {
	out := make([]standing, 0, len(rows))
	for _, s := range rows {
		if s.visible() {
			out = append(out, s)
		}
	}
	return out
}

func lastResultAt(rows []standing) *time.Time {
	var last *time.Time
	for _, s := range rows {
		if s.visible() && (last == nil || s.Result.ModifiedAt.After(*last)) {
			at := s.Result.ModifiedAt
			last = &at
		}
	}
	return last
}

// teasers are the photos of the athletes who entered a result last.
func teasers(results []standing, avatarURL avatarFunc) []Avatar {
	latest := slices.Clone(results)
	slices.SortStableFunc(latest, func(a, b standing) int { return b.Result.SubmittedAt.Compare(a.Result.SubmittedAt) })
	out := make([]Avatar, 0, teaserSize)
	for _, s := range latest[:min(len(latest), teaserSize)] {
		out = append(out, Avatar{AvatarURL: avatarURL.of(s)})
	}
	return out
}

// buildCard fills what the list and the ranking share. rows are all participants; the
// viewer's own row decides whether the leaderboard is locked.
func buildCard(p participation, rows []standing, viewer uuid.UUID, avatarURL avatarFunc) (Card, standing) {
	me, _ := find(rows, viewer)
	results := ranked(rows)
	// A hidden result is neither submitted nor missing.
	notSubmitted := 0
	for _, s := range rows {
		if s.Result == nil {
			notSubmitted++
		}
	}
	card := Card{
		LeaderboardID:      p.LeaderboardID,
		Title:              p.Title,
		ScoreType:          p.ScoreType,
		TrainerID:          p.TrainerID,
		TrainerDisplayName: p.TrainerDisplayName,
		ProgramID:          p.ProgramID,
		ProgramName:        p.ProgramName,
		ProgramNameRu:      p.ProgramNameRu,
		DayKey:             p.DayKey,
		WeekNumber:         p.WeekNumber,
		DayNumber:          p.DayNumber,
		ParticipantsCount:  len(rows),
		SubmittedCount:     len(results),
		NotSubmittedCount:  notSubmitted,
		TeaserAvatars:      []Avatar{},
	}
	if me.Result == nil {
		card.TeaserAvatars = teasers(results, avatarURL)
	}
	return card, me
}

func buildListItem(p participation, rows []standing, viewer uuid.UUID, avatarURL avatarFunc) ListItem {
	card, me := buildCard(p, rows, viewer, avatarURL)
	item := ListItem{
		Card:         card,
		BlockType:    p.BlockType,
		LastResultAt: lastResultAt(rows),
		MyStatus:     MyStatusNotSubmitted,
		Top:          []TopEntry{},
	}
	if me.Result == nil {
		return item
	}
	score := me.Result.Score
	item.MyStatus, item.MyRank, item.MyScore = MyStatusSubmitted, me.place(), &score
	if !me.visible() {
		item.MyStatus = MyStatusHidden
	}
	item.MyReactionsCount = me.Result.ReactionsCount
	results := ranked(rows)
	for _, s := range results[:min(len(results), topSize)] {
		item.Top = append(item.Top, TopEntry{
			Rank: s.Rank, DisplayName: s.DisplayName, AvatarURL: avatarURL.of(s), Score: s.Result.Score,
		})
	}
	return item
}

// buildRanking returns the ranking without its block exercises.
func buildRanking(p participation, rows []standing, viewer uuid.UUID, avatarURL avatarFunc) Ranking {
	card, me := buildCard(p, rows, viewer, avatarURL)
	out := Ranking{
		Card: card,
		Block: Block{
			BlockType: p.BlockType, Instruction: p.Instruction, Rounds: p.Rounds, DurationSec: p.DurationSec,
			TimeCapSec: p.TimeCapSec, WorkSec: p.WorkSec, RestSec: p.RestSec, Exercises: []BlockExercise{},
		},
		Locked:  me.Result == nil,
		Entries: []Entry{},
	}
	if me.Result == nil {
		return out
	}
	r := me.Result
	out.MyResult = &MyResult{
		ResultID: r.ID, Rank: me.place(), Score: r.Score, Note: r.Note, Hidden: r.Hidden,
		SubmittedAt: r.SubmittedAt, ModifiedAt: r.ModifiedAt,
	}
	for _, s := range ranked(rows) {
		out.Entries = append(out.Entries, Entry{
			Rank: s.Rank, ResultID: s.Result.ID, UserID: s.UserID, DisplayName: s.DisplayName,
			AvatarURL: avatarURL.of(s), Score: s.Result.Score, IsMe: s.UserID == viewer,
			ReactionsCount: s.Result.ReactionsCount, ReactedByMe: s.Result.ReactedByMe,
		})
	}
	return out
}

// sortListItems puts the leaderboards with the latest result first and those without a
// result last, otherwise keeping the order they came in.
func sortListItems(items []ListItem) {
	slices.SortStableFunc(items, func(a, b ListItem) int {
		switch {
		case a.LastResultAt != nil && b.LastResultAt != nil:
			return b.LastResultAt.Compare(*a.LastResultAt)
		case a.LastResultAt != nil:
			return -1
		case b.LastResultAt != nil:
			return 1
		}
		return 0
	})
}

// planWrite checks a result against the block the athlete is on now and says whether
// anything has to be written: the same result sent again changes nothing.
func planWrite(p participation, stored *storedResult, req ResultRequest) (bool, error) {
	if req.ProgramVersionID != p.ProgramVersionID {
		return false, ErrProgramChanged
	}
	if err := req.Validate(p.ScoreType, p.TimeCapSec); err != nil {
		return false, fmt.Errorf("%w: %v", ErrInvalidScore, err)
	}
	same := stored != nil && stored.Note == req.Note && stored.Score.IsCapped == req.IsCapped &&
		maps.Equal(stored.Score.values(), req.values())
	return !same, nil
}

// overtaken returns the athletes a result write of writer moved to a worse place, in the
// order of after. A hidden result overtakes nobody and is not overtaken. Only those the
// writer now ranks above count: a place lost to a change of participants between the two
// reads is not the writer's doing.
func overtaken(before, after []standing, writer uuid.UUID) []uuid.UUID {
	me, ok := find(after, writer)
	if !ok || !me.visible() {
		return nil
	}
	was := make(map[uuid.UUID]int, len(before))
	for _, s := range before {
		if s.visible() {
			was[s.UserID] = s.Rank
		}
	}
	var out []uuid.UUID
	for _, s := range after {
		rank, ranked := was[s.UserID]
		if ranked && s.visible() && s.Rank > rank && s.Rank > me.Rank {
			out = append(out, s.UserID)
		}
	}
	return out
}
