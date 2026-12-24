package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
)

func TestUpdateMe_storesCleanedName(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{"line break and override", `{"name":"\u202eIvan\r\n\u200bPetrov\u0000"}`, "Ivan Petrov"},
		{"nothing visible is an empty name", `{"name":"\u200b\u2066\ufeff"}`, ""},
		{"limit applies to the cleaned name", `{"name":"` + strings.Repeat("я", 100) + `\u200b"}`, strings.Repeat("я", 100)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &fakeAuthStore{profile: UserProfile{Name: "Before"}}
			h := testAuthHandlers(testAuthService(store))
			req := httptest.NewRequest(http.MethodPatch, "/auth/me", strings.NewReader(tt.body))
			req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			rec := httptest.NewRecorder()
			c := echo.New().NewContext(req, rec)
			c.Set(ContextUserIDKey, uuid.New())

			if err := h.UpdateMe(c); err != nil {
				t.Fatalf("UpdateMe: %v", err)
			}
			assertHTTPStatus(t, rec, http.StatusOK)
			var resp MeResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if store.profile.Name != tt.want || resp.Name != tt.want {
				t.Errorf("stored = %q, answered = %q, want %q", store.profile.Name, resp.Name, tt.want)
			}
		})
	}
}

func TestService_SignIn_storesCleanedName(t *testing.T) {
	const dirty, clean = "\u202eIvan\n\u200bPetrov\x00", "Ivan Petrov"
	const invisible = "\u200b\u2066\ufeff"
	// The cut at 100 characters falls right after a space, then right after a joiner.
	cutAtSpace := strings.Repeat("я", 99) + " Петров"
	cutAtJoiner := strings.Repeat("я", 98) + "👨\u200d👩"

	tests := []struct {
		name        string
		provider    string
		tokenName   string
		requestName string
		want        string
	}{
		{"google token name", ProviderGoogle, dirty, "", clean},
		{"apple request name", ProviderApple, "", dirty, clean},
		{"apple token name", ProviderApple, dirty, "Request Name", clean},
		{"invisible token name falls back to request name", ProviderApple, invisible, dirty, clean},
		{"nothing visible is an empty name", ProviderGoogle, invisible, "", ""},
		{"cut leaves no trailing space", ProviderGoogle, cutAtSpace, "", strings.Repeat("я", 99)},
		{"cut leaves no trailing joiner", ProviderGoogle, cutAtJoiner, "", strings.Repeat("я", 98) + "👨"},
	}
	for _, tt := range tests {
		for _, created := range []bool{true, false} {
			account := "existing account"
			if created {
				account = "new account"
			}
			t.Run(tt.name+", "+account, func(t *testing.T) {
				store := &fakeAuthStore{clientCreated: created}
				svc := testAuthService(store)
				verifier := fakeIDTokenVerifier{claims: IDTokenClaims{
					Subject: "s", Name: tt.tokenName, Nonce: hashedNonce(testAppleNonce),
				}}
				svc.googleVerifier = verifier
				svc.appleVerifier = verifier

				var err error
				if tt.provider == ProviderGoogle {
					_, err = svc.SignInWithGoogle(context.Background(), "raw", "")
				} else {
					_, err = svc.SignInWithApple(context.Background(), "raw", tt.requestName, testAppleNonce)
				}
				if err != nil {
					t.Fatalf("sign-in error = %v", err)
				}
				// The identity carries the name a new account is inserted with.
				if len(store.clientCalls) != 1 || store.clientCalls[0].DisplayName != tt.want {
					t.Fatalf("identity calls = %+v, want name %+q", store.clientCalls, tt.want)
				}
				if created || tt.want == "" {
					if len(store.fillCalls) != 0 {
						t.Errorf("fill calls = %+v, want none", store.fillCalls)
					}
					return
				}
				if len(store.fillCalls) != 1 || store.fillCalls[0].name != tt.want {
					t.Errorf("fill calls = %+v, want name %+q", store.fillCalls, tt.want)
				}
			})
		}
	}
}
