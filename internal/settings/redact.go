package settings

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
)

// secretSettings are the pg_settings names whose whole value is withheld.
// They hold connection strings and shell commands, which routinely carry
// passwords, tokens and key paths. PostgreSQL itself shows primary_conninfo
// only to superusers and pg_read_all_settings members.
var secretSettings = map[string]bool{
	"primary_conninfo":        true,
	"ssl_passphrase_command":  true,
	"archive_command":         true,
	"restore_command":         true,
	"archive_cleanup_command": true,
	"recovery_end_command":    true,
}

// IsSecretSetting reports whether the value of the named setting is withheld.
func IsSecretSetting(name string) bool {
	return secretSettings[name]
}

var (
	// password=value, password='quoted value', in any setting.
	passwordKVRe = regexp.MustCompile(`(?i)((?:password|passwd)\s*=\s*)('(?:[^'\\]|\\.)*'|"(?:[^"\\]|\\.)*"|[^\s'"]+)`)
	// scheme://user:password@host
	passwordURIRe = regexp.MustCompile(`(://[^:/@\s]+:)([^@/\s]+)(@)`)
	// A value this package has already redacted.
	redactedRe = regexp.MustCompile(`^<redacted [0-9a-f]{16}>$`)
)

const maskedPassword = "<redacted>"

// Redactor removes secrets from pg_settings values.
type Redactor struct {
	key []byte
}

// NewRedactor returns a Redactor that fingerprints with the given HMAC key.
// The key must stay out of API responses: a fingerprint made with a known key
// lets a reader test guesses of the value offline.
func NewRedactor(key []byte) *Redactor {
	return &Redactor{key: key}
}

// fingerprint returns a short keyed digest of a setting's value. Equal values
// of the same setting give equal fingerprints, so a diff shows a change
// without showing the value.
func (r *Redactor) fingerprint(name, value string) string {
	mac := hmac.New(sha256.New, r.key)
	mac.Write([]byte(name))
	mac.Write([]byte{0})
	mac.Write([]byte(value))
	return hex.EncodeToString(mac.Sum(nil))[:16]
}

// Redact returns the value to store and show for a setting.
//
//   - A secret setting (see secretSettings) with a non-empty value becomes
//     "<redacted FINGERPRINT>".
//   - Any other value has passwords masked ("password=<redacted>",
//     "scheme://user:<redacted>@host"). When something was masked, a
//     fingerprint of the original is appended so that a password-only change
//     still shows as a change.
//   - Everything else is returned unchanged.
//
// Redact is idempotent: a redacted value is returned as it is.
func (r *Redactor) Redact(name, value string) string {
	if value == "" {
		return value
	}
	if secretSettings[name] {
		if redactedRe.MatchString(value) {
			return value
		}
		return "<redacted " + r.fingerprint(name, value) + ">"
	}
	masked := passwordKVRe.ReplaceAllString(value, "${1}"+maskedPassword)
	masked = passwordURIRe.ReplaceAllString(masked, "${1}"+maskedPassword+"${3}")
	if masked == value {
		return value
	}
	return masked + " <redacted " + r.fingerprint(name, value) + ">"
}

// RedactSettings redacts every value of a settings map in place and reports
// whether any value changed.
func (r *Redactor) RedactSettings(m map[string]SettingValue) bool {
	changed := false
	for name, v := range m {
		red := r.Redact(name, v.Setting)
		if red != v.Setting {
			v.Setting = red
			m[name] = v
			changed = true
		}
	}
	return changed
}
