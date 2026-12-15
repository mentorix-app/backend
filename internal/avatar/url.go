// Package avatar holds everything about a user's profile photo that does not depend on HTTP
// routing or authentication: the signed photo URL, the upload pipeline, and the storage of
// the uploaded photo. It must not import auth or trainerclient, which both build photo URLs.
package avatar

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"strconv"
	"time"

	"github.com/google/uuid"
)

const (
	urlTTL = 24 * time.Hour
	// versionLen is how many characters of the etag go into the v parameter.
	versionLen = 16
)

// BuildURL returns the signed relative URL of a user's photo, or "" when there is nothing to
// show: no uploaded photo (etag is empty), no Telegram photo (telegramFilePath is empty), or no
// secret. The link is valid for 24 hours.
//
// v is the start of the etag of the uploaded photo. It is not part of the signature: it only
// makes the URL change when the photo does, so a client cache keyed by URL never serves the
// old image.
func BuildURL(userID uuid.UUID, telegramFilePath, etag, secret string) string {
	if (telegramFilePath == "" && etag == "") || secret == "" {
		return ""
	}
	exp := time.Now().Add(urlTTL).Unix()
	u := fmt.Sprintf("/users/%s/avatar?exp=%d&sig=%s", userID, exp, sign(secret, userID, exp))
	if etag != "" {
		v := etag
		if len(v) > versionLen {
			v = v[:versionLen]
		}
		u += "&v=" + url.QueryEscape(v)
	}
	return u
}

// VerifyURL reports whether sig is the signature of the user's photo link with the expiry exp.
// The path and v are not signed, so a link issued under the old
// /trainer/clients/{id}/avatar path verifies too.
func VerifyURL(secret string, userID uuid.UUID, exp int64, sig string) bool {
	if secret == "" || sig == "" || exp <= 0 {
		return false
	}
	if time.Now().Unix() > exp {
		return false
	}
	return hmac.Equal([]byte(sign(secret, userID, exp)), []byte(sig))
}

func sign(secret string, userID uuid.UUID, exp int64) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte("avatar:"))
	_, _ = mac.Write([]byte(userID.String()))
	_, _ = mac.Write([]byte(":"))
	_, _ = mac.Write([]byte(strconv.FormatInt(exp, 10)))
	return hex.EncodeToString(mac.Sum(nil))
}
