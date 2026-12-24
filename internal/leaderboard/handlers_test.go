package leaderboard

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"mentorix-backend/internal/auth"
	httpx "mentorix-backend/internal/http"
)

type fakeAPI struct {
	err       error
	calls     int
	programID *uuid.UUID
	request   ResultRequest
	reaction  string
}

func (f *fakeAPI) List(_ context.Context, _ uuid.UUID, programID *uuid.UUID) (ListResponse, error) {
	f.calls++
	f.programID = programID
	return ListResponse{Items: []ListItem{}}, f.err
}

func (f *fakeAPI) Get(context.Context, uuid.UUID, uuid.UUID) (Ranking, error) {
	f.calls++
	return Ranking{}, f.err
}

func (f *fakeAPI) PutResult(_ context.Context, _, _ uuid.UUID, req ResultRequest) (ResultResponse, error) {
	f.calls++
	f.request = req
	return ResultResponse{}, f.err
}

func (f *fakeAPI) DeleteResult(context.Context, uuid.UUID, uuid.UUID) error {
	f.calls++
	return f.err
}

func (f *fakeAPI) PutReaction(context.Context, uuid.UUID, uuid.UUID) (ReactionState, error) {
	f.calls++
	f.reaction = "put"
	return ReactionState{ReactionsCount: 1, ReactedByMe: true}, f.err
}

func (f *fakeAPI) DeleteReaction(context.Context, uuid.UUID, uuid.UUID) (ReactionState, error) {
	f.calls++
	f.reaction = "delete"
	return ReactionState{}, f.err
}

func (f *fakeAPI) TrainerList(context.Context, uuid.UUID, uuid.UUID) (TrainerListResponse, error) {
	f.calls++
	return TrainerListResponse{Items: []TrainerListItem{}}, f.err
}

func (f *fakeAPI) TrainerRanking(context.Context, uuid.UUID, uuid.UUID, uuid.UUID) (TrainerRanking, error) {
	f.calls++
	return TrainerRanking{}, f.err
}

func serve(api *fakeAPI, handle func(*Handlers) echo.HandlerFunc, target, body string, params map[string]string, signedIn bool) *httptest.ResponseRecorder {
	e := echo.New()
	e.HTTPErrorHandler = httpx.ErrorHandler
	req := httptest.NewRequest(http.MethodPut, target, strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	var names, values []string
	for k, v := range params {
		names, values = append(names, k), append(values, v)
	}
	c.SetParamNames(names...)
	c.SetParamValues(values...)
	if signedIn {
		c.Set(auth.ContextUserIDKey, uuid.New())
	}
	h := &Handlers{svc: api}
	if err := handle(h)(c); err != nil {
		e.HTTPErrorHandler(err, c)
	}
	return rec
}

func code(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body httpx.ErrorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q: %v", rec.Body.String(), err)
	}
	return body.Code
}

var routes = map[string]struct {
	handle  func(*Handlers) echo.HandlerFunc
	params  []string
	success int
}{
	"list":            {func(h *Handlers) echo.HandlerFunc { return h.List }, nil, 200},
	"get":             {func(h *Handlers) echo.HandlerFunc { return h.Get }, []string{"leaderboard_id"}, 200},
	"put":             {func(h *Handlers) echo.HandlerFunc { return h.PutResult }, []string{"leaderboard_id"}, 200},
	"delete":          {func(h *Handlers) echo.HandlerFunc { return h.DeleteResult }, []string{"leaderboard_id"}, 204},
	"put reaction":    {func(h *Handlers) echo.HandlerFunc { return h.PutReaction }, []string{"result_id"}, 200},
	"delete reaction": {func(h *Handlers) echo.HandlerFunc { return h.DeleteReaction }, []string{"result_id"}, 200},
	"trainer list":    {func(h *Handlers) echo.HandlerFunc { return h.TrainerList }, []string{"program_id"}, 200},
	"trainer ranking": {func(h *Handlers) echo.HandlerFunc { return h.TrainerRanking }, []string{"program_id", "leaderboard_id"}, 200},
}

func TestHandlers_statusAndCodes(t *testing.T) {
	body := `{"program_version_id":"` + uuid.NewString() + `","reps":5}`
	for name, route := range routes {
		params := map[string]string{}
		for _, p := range route.params {
			params[p] = uuid.NewString()
		}
		api := &fakeAPI{}
		if rec := serve(api, route.handle, "/", body, params, true); rec.Code != route.success || api.calls != 1 {
			t.Errorf("%s: %d after %d calls: %s", name, rec.Code, api.calls, rec.Body)
		}
		api = &fakeAPI{}
		if rec := serve(api, route.handle, "/", body, params, false); rec.Code != 401 || api.calls != 0 {
			t.Errorf("%s signed out: %d", name, rec.Code)
		}
		for _, p := range route.params {
			bad := map[string]string{}
			for k, v := range params {
				bad[k] = v
			}
			bad[p] = "x"
			api = &fakeAPI{}
			if rec := serve(api, route.handle, "/", body, bad, true); rec.Code != 400 || api.calls != 0 {
				t.Errorf("%s bad %s: %d", name, p, rec.Code)
			}
		}
		for _, tc := range []struct {
			err    error
			status int
			code   string
		}{
			{ErrNotFound, 404, "leaderboard_not_found"},
			{ErrProgramNotFound, 404, "not_found"},
			{ErrProgramChanged, 409, "program_changed"},
			{ErrInvalidScore, 400, "invalid_score"},
			{ErrInvalidInput, 400, "bad_request"},
			{ErrLocked, 403, "leaderboard_locked"},
			{ErrOwnResult, 422, "cannot_react_own_result"},
			{errors.New("secret cause"), 500, "internal_error"},
		} {
			rec := serve(&fakeAPI{err: tc.err}, route.handle, "/", body, params, true)
			if rec.Code != tc.status || code(t, rec) != tc.code || strings.Contains(rec.Body.String(), "secret") {
				t.Errorf("%s %v: %d %s", name, tc.err, rec.Code, rec.Body)
			}
		}
	}
}

func TestHandlers_List_programFilter(t *testing.T) {
	list := routes["list"].handle
	id := uuid.New()
	api := &fakeAPI{}
	if rec := serve(api, list, "/?program_id="+id.String(), "", nil, true); rec.Code != 200 || api.programID == nil || *api.programID != id {
		t.Fatalf("%d %v", rec.Code, api.programID)
	}
	api = &fakeAPI{}
	if rec := serve(api, list, "/", "", nil, true); rec.Code != 200 || api.programID != nil {
		t.Fatalf("%d %v", rec.Code, api.programID)
	}
	api = &fakeAPI{}
	if rec := serve(api, list, "/?program_id=x", "", nil, true); rec.Code != 400 || api.calls != 0 {
		t.Fatalf("%d", rec.Code)
	}
}

func TestHandlers_PutResult_body(t *testing.T) {
	put := routes["put"].handle
	params := map[string]string{"leaderboard_id": uuid.NewString()}
	version := uuid.New()
	api := &fakeAPI{}
	rec := serve(api, put, "/", `{"program_version_id":"`+version.String()+`","is_capped":true,"reps":142,"note":"n"}`, params, true)
	got := api.request
	if rec.Code != 200 || got.ProgramVersionID != version || !got.IsCapped || got.Reps == nil || *got.Reps != 142 || got.Note != "n" {
		t.Fatalf("%d %+v", rec.Code, got)
	}
	for name, body := range map[string]string{
		"invalid json": `{`,
		"no version":   `{"reps":5}`,
		"empty":        ``,
		"fraction":     `{"program_version_id":"` + version.String() + `","reps":5.5}`,
	} {
		api := &fakeAPI{}
		if rec := serve(api, put, "/", body, params, true); rec.Code != 400 || api.calls != 0 {
			t.Errorf("%s: %d after %d calls", name, rec.Code, api.calls)
		}
	}
}

func TestHandlers_reaction_body(t *testing.T) {
	params := map[string]string{"result_id": uuid.NewString()}
	for name, want := range map[string]string{
		"put reaction":    `{"reactions_count":1,"reacted_by_me":true}`,
		"delete reaction": `{"reactions_count":0,"reacted_by_me":false}`,
	} {
		api := &fakeAPI{}
		rec := serve(api, routes[name].handle, "/", "", params, true)
		if got := strings.TrimSpace(rec.Body.String()); rec.Code != 200 || got != want {
			t.Errorf("%s: %d %s", name, rec.Code, got)
		}
		if !strings.HasPrefix(name, api.reaction) {
			t.Errorf("%s called %q", name, api.reaction)
		}
	}
}
