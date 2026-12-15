package avatar

import (
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

const testSecret = "test-jwt-secret-at-least-32-chars-long"

func TestBuildURL_emptyWithoutAPhotoOrSecret(t *testing.T) {
	id := uuid.New()
	if got := BuildURL(id, "", "", testSecret); got != "" {
		t.Fatalf("no photo: url = %q, want empty", got)
	}
	if got := BuildURL(id, "photos/a.jpg", "", ""); got != "" {
		t.Fatalf("no secret, Telegram photo: url = %q, want empty", got)
	}
	if got := BuildURL(id, "", "abcdef", ""); got != "" {
		t.Fatalf("no secret, uploaded photo: url = %q, want empty", got)
	}
}

func TestBuildURL_telegramPhotoHasNoVersion(t *testing.T) {
	id := uuid.New()
	u := mustParse(t, BuildURL(id, "photos/a.jpg", "", testSecret))
	if want := "/users/" + id.String() + "/avatar"; u.Path != want {
		t.Fatalf("path = %q, want %q", u.Path, want)
	}
	if u.Query().Has("v") {
		t.Fatalf("query %q carries v for a Telegram photo", u.RawQuery)
	}
}

func TestBuildURL_uploadedPhotoCarriesTheEtagPrefix(t *testing.T) {
	id := uuid.New()
	etag := "0123456789abcdef0123456789abcdef"
	u := mustParse(t, BuildURL(id, "photos/a.jpg", etag, testSecret))
	if got := u.Query().Get("v"); got != "0123456789abcdef" {
		t.Fatalf("v = %q, want the first 16 characters of the etag", got)
	}
	short := mustParse(t, BuildURL(id, "", "abc", testSecret))
	if got := short.Query().Get("v"); got != "abc" {
		t.Fatalf("v of a short etag = %q, want abc", got)
	}
}

func TestBuildURL_signatureVerifies(t *testing.T) {
	id := uuid.New()
	u := mustParse(t, BuildURL(id, "", "0123456789abcdef0123", testSecret))
	exp, err := strconv.ParseInt(u.Query().Get("exp"), 10, 64)
	if err != nil {
		t.Fatalf("exp: %v", err)
	}
	if !VerifyURL(testSecret, id, exp, u.Query().Get("sig")) {
		t.Fatal("the signature of a built URL must verify")
	}
	if exp < time.Now().Add(23*time.Hour).Unix() || exp > time.Now().Add(25*time.Hour).Unix() {
		t.Fatalf("exp = %d, want about 24 hours ahead", exp)
	}
}

func TestVerifyURL_acceptsASignatureIssuedBeforeThePathChanged(t *testing.T) {
	id := uuid.New()
	exp := time.Now().Add(time.Hour).Unix()
	// The pre-deploy format signed "avatar:"+id+":"+exp; the path was not part of it.
	if !VerifyURL(testSecret, id, exp, sign(testSecret, id, exp)) {
		t.Fatal("expected the legacy signature to verify")
	}
}

func TestVerifyURL_rejects(t *testing.T) {
	id := uuid.New()
	exp := time.Now().Add(time.Hour).Unix()
	good := sign(testSecret, id, exp)
	cases := map[string]bool{
		"expired":     VerifyURL(testSecret, id, time.Now().Add(-time.Hour).Unix(), sign(testSecret, id, time.Now().Add(-time.Hour).Unix())),
		"bad sig":     VerifyURL(testSecret, id, exp, "bad"),
		"empty sig":   VerifyURL(testSecret, id, exp, ""),
		"no secret":   VerifyURL("", id, exp, good),
		"other user":  VerifyURL(testSecret, uuid.New(), exp, good),
		"zero exp":    VerifyURL(testSecret, id, 0, good),
		"other exp":   VerifyURL(testSecret, id, exp+1, good),
		"other key":   VerifyURL("another-secret-another-secret-123", id, exp, good),
		"upper-cased": VerifyURL(testSecret, id, exp, strings.ToUpper(good)),
	}
	for name, ok := range cases {
		if ok {
			t.Errorf("%s: verified, want rejected", name)
		}
	}
}

func mustParse(t *testing.T, raw string) *url.URL {
	t.Helper()
	if raw == "" {
		t.Fatal("empty url")
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	return u
}
