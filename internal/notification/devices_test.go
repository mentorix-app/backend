package notification

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"mentorix-backend/internal/auth"
	httpx "mentorix-backend/internal/http"
)

const hexToken = "A1B2C3D4E5F60718293A4B5C6D7E8F90a1b2c3d4e5f60718293a4b5c6d7e8f90"

type fakeDevices struct {
	registered         []DeviceRequest
	user, installation uuid.UUID
	calls              int
	err                error
}

func (f *fakeDevices) Register(_ context.Context, userID, installationID uuid.UUID, d DeviceRequest) error {
	f.calls++
	f.user, f.installation = userID, installationID
	f.registered = append(f.registered, d)
	return f.err
}

func (f *fakeDevices) Unregister(_ context.Context, userID, installationID uuid.UUID) error {
	f.calls++
	f.user, f.installation = userID, installationID
	return f.err
}

func deviceCall(t *testing.T, svc *fakeDevices, method, installation string, userID uuid.UUID, body string) *httptest.ResponseRecorder {
	t.Helper()
	e := echo.New()
	e.HTTPErrorHandler = httpx.ErrorHandler
	NewDeviceHandlers(svc, handlerTestSecret).Mount(e)
	req := httptest.NewRequest(method, "/client/push-devices/"+installation, strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	if userID != uuid.Nil {
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{
			Issuer: auth.Issuer, Subject: userID.String(), ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		}).SignedString([]byte(handlerTestSecret))
		if err != nil {
			t.Fatalf("sign token: %v", err)
		}
		req.Header.Set(echo.HeaderAuthorization, "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func deviceBody(platform, environment, token, extra string) string {
	return `{"platform":"` + platform + `","apns_environment":"` + environment + `","push_token":"` + token + `"` + extra + `}`
}

func TestDeviceRoutes_requireAToken(t *testing.T) {
	svc := &fakeDevices{}
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		if rec := deviceCall(t, svc, method, uuid.NewString(), uuid.Nil, ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401", method, rec.Code)
		}
	}
	if svc.calls != 0 {
		t.Fatalf("service calls = %d", svc.calls)
	}
}

func TestDevicePut_registersForTheCaller(t *testing.T) {
	svc := &fakeDevices{}
	user, installation := uuid.New(), uuid.New()

	rec := deviceCall(t, svc, http.MethodPut, installation.String(), user,
		deviceBody("ios", "sandbox", hexToken, `,"app_version":"1.2.3","locale":"en-US"`))

	want := DeviceRequest{Platform: "ios", ApnsEnvironment: "sandbox", PushToken: strings.ToLower(hexToken), AppVersion: "1.2.3", Locale: "en-US"}
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 || svc.user != user || svc.installation != installation ||
		len(svc.registered) != 1 || svc.registered[0] != want {
		t.Fatalf("status = %d, registered = %+v", rec.Code, svc.registered)
	}
}

func TestDevicePut_defaultsTheOptionalFields(t *testing.T) {
	svc := &fakeDevices{}

	rec := deviceCall(t, svc, http.MethodPut, uuid.NewString(), uuid.New(), deviceBody("ios", "production", hexToken, ""))

	if rec.Code != http.StatusNoContent || svc.registered[0].Locale != "ru" || svc.registered[0].AppVersion != "" {
		t.Fatalf("status = %d, registered = %+v", rec.Code, svc.registered)
	}
}

func TestDevicePut_rejectsBadInputWithoutRepeatingTheToken(t *testing.T) {
	good := deviceBody("ios", "production", hexToken, "")
	tests := map[string]struct{ installation, body string }{
		"installation id":     {"not-a-uuid", good},
		"empty body":          {"", ""},
		"broken json":         {"", `{"push_token":"` + hexToken},
		"wrong type":          {"", `{"platform":"ios","apns_environment":"production","push_token":123}`},
		"android":             {"", deviceBody("android", "production", hexToken, "")},
		"environment":         {"", deviceBody("ios", "staging", hexToken, "")},
		"no token":            {"", deviceBody("ios", "production", "", "")},
		"token not hex":       {"", deviceBody("ios", "production", strings.Repeat("g", 64), "")},
		"token with a path":   {"", deviceBody("ios", "production", "../../"+hexToken, "")},
		"token too short":     {"", deviceBody("ios", "production", "ab", "")},
		"token of odd length": {"", deviceBody("ios", "production", hexToken+"a", "")},
		"token too long":      {"", deviceBody("ios", "production", strings.Repeat("ab", 300), "")},
		"long version":        {"", deviceBody("ios", "production", hexToken, `,"app_version":"`+strings.Repeat("1", 65)+`"`)},
		"long locale":         {"", deviceBody("ios", "production", hexToken, `,"locale":"`+strings.Repeat("a", 36)+`"`)},
		"zero byte":           {"", deviceBody("ios", "production", hexToken, `,"locale":"r\u0000u"`)},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			svc := &fakeDevices{}
			installation := tt.installation
			if installation == "" {
				installation = uuid.NewString()
			}

			rec := deviceCall(t, svc, http.MethodPut, installation, uuid.New(), tt.body)

			if rec.Code != http.StatusBadRequest || svc.calls != 0 {
				t.Fatalf("status = %d, calls = %d, body = %s", rec.Code, svc.calls, rec.Body)
			}
			if strings.Contains(strings.ToLower(rec.Body.String()), "a1b2c3d4") {
				t.Fatalf("body repeats the token: %s", rec.Body)
			}
		})
	}
}

func TestDeviceRoutes_serviceErrors(t *testing.T) {
	body := deviceBody("ios", "production", hexToken, "")
	gone := &fakeDevices{err: ErrUserNotFound}
	rec := deviceCall(t, gone, http.MethodPut, uuid.NewString(), uuid.New(), body)
	if rec.Code != http.StatusNotFound || errorCode(t, rec) != httpx.CodeUserNotFound {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		broken := &fakeDevices{err: errors.New("db: " + hexToken)}
		rec := deviceCall(t, broken, method, uuid.NewString(), uuid.New(), body)
		if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), hexToken) {
			t.Fatalf("%s: status = %d, body = %s", method, rec.Code, rec.Body)
		}
	}
}

func TestDeviceDelete(t *testing.T) {
	svc := &fakeDevices{}
	user, installation := uuid.New(), uuid.New()

	rec := deviceCall(t, svc, http.MethodDelete, installation.String(), user, "")

	if rec.Code != http.StatusNoContent || svc.calls != 1 || svc.user != user || svc.installation != installation {
		t.Fatalf("status = %d, service = %+v", rec.Code, svc)
	}
	if rec := deviceCall(t, svc, http.MethodDelete, "nope", user, ""); rec.Code != http.StatusBadRequest || svc.calls != 1 {
		t.Fatalf("bad id: status = %d", rec.Code)
	}
}
