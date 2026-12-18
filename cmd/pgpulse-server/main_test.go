package main

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/ios9000/PGPulse_01/internal/auth"
	"github.com/ios9000/PGPulse_01/internal/config"
)

type fakeUsers map[string]*auth.User

func (f fakeUsers) GetByUsername(_ context.Context, username string) (*auth.User, error) {
	if u, ok := f[username]; ok {
		return u, nil
	}
	return nil, auth.ErrUserNotFound
}

func TestWarnPlaceholderAdminPassword(t *testing.T) {
	hash := func(pw string) string {
		h, err := auth.HashPassword(pw, 4)
		if err != nil {
			t.Fatalf("HashPassword: %v", err)
		}
		return h
	}
	tests := []struct {
		name    string
		users   fakeUsers
		initial *config.InitialAdminConfig
		want    bool
	}{
		{name: "no users", users: fakeUsers{}, want: false},
		{
			name:  "admin with changeme",
			users: fakeUsers{"admin": {Username: "admin", PasswordHash: hash("changeme"), Active: true}},
			want:  true,
		},
		{
			name:  "admin with CHANGE_ME",
			users: fakeUsers{"admin": {Username: "admin", PasswordHash: hash("CHANGE_ME"), Active: true}},
			want:  true,
		},
		{
			name:  "admin with a real password",
			users: fakeUsers{"admin": {Username: "admin", PasswordHash: hash("correct horse"), Active: true}},
			want:  false,
		},
		{
			name:  "inactive admin with changeme",
			users: fakeUsers{"admin": {Username: "admin", PasswordHash: hash("changeme"), Active: false}},
			want:  false,
		},
		{
			name:    "configured initial admin with changeme",
			users:   fakeUsers{"root": {Username: "root", PasswordHash: hash("changeme"), Active: true}},
			initial: &config.InitialAdminConfig{Username: "root", Password: "something-else"},
			want:    true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&buf, nil))
			got := warnPlaceholderAdminPassword(context.Background(), tt.users, tt.initial, logger)
			if got != tt.want {
				t.Errorf("warnPlaceholderAdminPassword() = %v, want %v", got, tt.want)
			}
			if logged := strings.Contains(buf.String(), "published example password"); logged != tt.want {
				t.Errorf("warning logged = %v, want %v", logged, tt.want)
			}
		})
	}
}
