package config

import (
	"crypto/elliptic"
	"strings"
	"testing"
)

const (
	testAPNSTeamID = "TEAM123456"
	testAPNSKeyID  = "KEY9876543"
)

func setAPNSEnv(t *testing.T, teamID, keyID, key string) {
	t.Helper()
	setMinimalEnv(t)
	t.Setenv("APNS_TEAM_ID", teamID)
	t.Setenv("APNS_KEY_ID", keyID)
	t.Setenv("APNS_PRIVATE_KEY", key)
}

func TestLoad_apns_offWhenNothingIsSet(t *testing.T) {
	for _, raw := range []string{"", " \t "} {
		setAPNSEnv(t, raw, raw, raw)

		cfg, err := Load()

		if err != nil || cfg.APNSTeamID != "" || cfg.APNSKeyID != "" || cfg.APNSPrivateKey != nil {
			t.Fatalf("Load(%q) = team %q, key id %q, key set %v, %v", raw, cfg.APNSTeamID, cfg.APNSKeyID, cfg.APNSPrivateKey != nil, err)
		}
	}
}

func TestLoad_apns_allSetAlsoOnOneLine(t *testing.T) {
	key := generateECKey(t, elliptic.P256())
	text := pkcs8PEM(t, key)
	for _, raw := range []string{text, strings.ReplaceAll(strings.TrimSpace(text), "\n", `\n`)} {
		setAPNSEnv(t, " "+testAPNSTeamID, testAPNSKeyID+" ", raw)

		cfg, err := Load()

		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if cfg.APNSTeamID != testAPNSTeamID || cfg.APNSKeyID != testAPNSKeyID ||
			cfg.APNSPrivateKey == nil || !cfg.APNSPrivateKey.Equal(key) {
			t.Fatalf("cfg = %q %q, key set %v", cfg.APNSTeamID, cfg.APNSKeyID, cfg.APNSPrivateKey != nil)
		}
	}
}

func TestLoad_apns_partialOrBadValuesStopTheStart(t *testing.T) {
	good := pkcs8PEM(t, generateECKey(t, elliptic.P256()))
	p384 := pkcs8PEM(t, generateECKey(t, elliptic.P384()))
	tests := map[string]struct {
		team, keyID, key string
		names            string
	}{
		"only team":   {testAPNSTeamID, "", "", "APNS_KEY_ID"},
		"only key id": {"", testAPNSKeyID, "", "APNS_TEAM_ID"},
		"only key":    {"", "", good, "APNS_TEAM_ID"},
		"missing key": {testAPNSTeamID, testAPNSKeyID, "", "APNS_PRIVATE_KEY"},
		"short team":  {"short-team", testAPNSKeyID, good, "APNS_TEAM_ID"},
		"bad key id":  {testAPNSTeamID, "lowercase1", good, "APNS_KEY_ID"},
		"not pem":     {testAPNSTeamID, testAPNSKeyID, "SECRETSECRETSECRET", "APNS_PRIVATE_KEY"},
		"not pkcs8":   {testAPNSTeamID, testAPNSKeyID, "-----BEGIN PRIVATE KEY-----\nU0VDUkVUU0VDUkVU\n-----END PRIVATE KEY-----\n", "APNS_PRIVATE_KEY"},
		"wrong curve": {testAPNSTeamID, testAPNSKeyID, p384, "APNS_PRIVATE_KEY"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			setAPNSEnv(t, tt.team, tt.keyID, tt.key)

			_, err := Load()

			if err == nil {
				t.Fatal("Load succeeded")
			}
			if !strings.Contains(err.Error(), tt.names) {
				t.Errorf("error %q does not name %s", err, tt.names)
			}
			assertNoKeyMaterial(t, err, tt.key)
			for _, value := range []string{"short-team", "lowercase1"} {
				if strings.Contains(err.Error(), value) {
					t.Errorf("error %q quotes a value", err)
				}
			}
		})
	}
}
