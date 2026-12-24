package exercise

import (
	"net/url"
	"strings"
)

// maxMediaURLLen bounds the media URLs a client receives.
const maxMediaURLLen = 2048

// SafeMediaURL returns the trimmed URL when it is an https URL with a host, no user info
// and at most maxMediaURLLen bytes, and "" otherwise. The catalog does not validate these
// fields at write time, and every linked client receives them.
func SafeMediaURL(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" || len(v) > maxMediaURLLen {
		return ""
	}
	u, err := url.Parse(v)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return ""
	}
	return v
}
