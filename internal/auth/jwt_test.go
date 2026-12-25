package auth

import (
	"errors"

	"testing"
	"time"
)

func newTestJWT() *JWTService {
	return NewJWTService("test-secret-that-is-at-least-32-chars!", "test-refresh-secret-at-least-32-chars!", 15*time.Minute, 7*24*time.Hour)
}

func testUser() *User {
	return &User{ID: 1, Username: "alice", Role: string(RoleSuperAdmin), Active: true}
}

func TestGenerateTokenPair_Valid(t *testing.T) {
	svc := newTestJWT()
	pair, err := svc.GenerateTokenPair(testUser())
	if err != nil {
		t.Fatalf("GenerateTokenPair error: %v", err)
	}
	if pair.AccessToken == "" {
		t.Error("AccessToken is empty")
	}
	if pair.RefreshToken == "" {
		t.Error("RefreshToken is empty")
	}
	if pair.ExpiresIn != int64((15 * time.Minute).Seconds()) {
		t.Errorf("ExpiresIn = %d, want %d", pair.ExpiresIn, int64((15*time.Minute).Seconds()))
	}
}

func TestValidateToken_Valid(t *testing.T) {
	svc := newTestJWT()
	pair, _ := svc.GenerateTokenPair(testUser())

	claims, err := svc.ValidateToken(pair.AccessToken)
	if err != nil {
		t.Fatalf("ValidateToken error: %v", err)
	}
	if claims.Username != "alice" {
		t.Errorf("Username = %q, want %q", claims.Username, "alice")
	}
	if claims.Role != string(RoleSuperAdmin) {
		t.Errorf("Role = %q, want %q", claims.Role, string(RoleSuperAdmin))
	}
	if claims.Type != TokenAccess {
		t.Errorf("Type = %q, want %q", claims.Type, TokenAccess)
	}
}

func TestValidateToken_Expired(t *testing.T) {
	// TTL in the past → token already expired.
	svc := NewJWTService("test-secret-that-is-at-least-32-chars!", "test-refresh-secret-at-least-32-chars!", -time.Second, time.Hour)
	pair, _ := svc.GenerateTokenPair(testUser())

	_, err := svc.ValidateToken(pair.AccessToken)
	if err == nil {
		t.Error("expected error for expired token, got nil")
	}
}

func TestValidateToken_WrongSigningMethod(t *testing.T) {
	// A token signed with a different secret should fail.
	svc1 := NewJWTService("test-secret-that-is-at-least-32-chars!", "test-refresh-secret-at-least-32-chars!", time.Hour, time.Hour)
	svc2 := NewJWTService("different-secret-at-least-32-characters!!", "different-refresh-at-least-32-characters!!", time.Hour, time.Hour)

	pair, _ := svc1.GenerateTokenPair(testUser())
	_, err := svc2.ValidateToken(pair.AccessToken)
	if err == nil {
		t.Error("expected error for mismatched secret, got nil")
	}
}

func TestValidateRefreshToken_Valid(t *testing.T) {
	svc := newTestJWT()
	pair, _ := svc.GenerateTokenPair(testUser())

	// Refresh token must parse successfully with the refresh secret and have the refresh type.
	claims, err := svc.ValidateRefreshToken(pair.RefreshToken)
	if err != nil {
		t.Fatalf("ValidateRefreshToken error: %v", err)
	}
	if claims.Type != TokenRefresh {
		t.Errorf("Type = %q, want %q", claims.Type, TokenRefresh)
	}
}

func TestValidateRefreshToken_RejectsAccessToken(t *testing.T) {
	svc := newTestJWT()
	pair, _ := svc.GenerateTokenPair(testUser())

	// Access token signed with access secret should fail validation against refresh secret.
	_, err := svc.ValidateRefreshToken(pair.AccessToken)
	if err == nil {
		t.Error("expected error when validating access token as refresh, got nil")
	}
}

func TestValidateToken_InvalidString(t *testing.T) {
	svc := newTestJWT()
	_, err := svc.ValidateToken("not.a.jwt")
	if err == nil {
		t.Error("expected error for invalid token string, got nil")
	}
}

func TestAccessTokenTTL(t *testing.T) {
	ttl := 30 * time.Minute
	svc := NewJWTService("test-secret-that-is-at-least-32-chars!", "test-refresh-secret-at-least-32-chars!", ttl, time.Hour)
	if svc.AccessTokenTTL() != ttl {
		t.Errorf("AccessTokenTTL() = %v, want %v", svc.AccessTokenTTL(), ttl)
	}
}

// With no separate refresh secret (or the same value), the refresh key is
// derived, so an access token is not a valid refresh token. This is the
// reproduction of review finding 1.4.
func TestValidateRefreshToken_AccessTokenRejectedWithoutSeparateSecret(t *testing.T) {
	const secret = "test-secret-that-is-at-least-32-chars!"
	for _, refreshSecret := range []string{"", secret} {
		svc := NewJWTService(secret, refreshSecret, time.Hour, time.Hour)
		pair, err := svc.GenerateTokenPair(testUser())
		if err != nil {
			t.Fatalf("GenerateTokenPair: %v", err)
		}
		if _, err := svc.ValidateRefreshToken(pair.AccessToken); err == nil {
			t.Errorf("refreshSecret=%q: access token accepted as a refresh token", refreshSecret)
		}
		if _, err := svc.ValidateToken(pair.RefreshToken); err == nil {
			t.Errorf("refreshSecret=%q: refresh token accepted as an access token", refreshSecret)
		}
		if _, err := svc.ValidateRefreshToken(pair.RefreshToken); err != nil {
			t.Errorf("refreshSecret=%q: own refresh token rejected: %v", refreshSecret, err)
		}
	}
}

// The type claim is checked on its own, independent of the signing key.
func TestValidateRefreshToken_ChecksType(t *testing.T) {
	svc := newTestJWT()
	// An access-type token signed with the refresh key.
	svc.secret = svc.refreshSecret
	token, err := svc.GenerateAccessToken(testUser())
	if err != nil {
		t.Fatalf("GenerateAccessToken: %v", err)
	}
	if _, err := svc.ValidateRefreshToken(token); !errors.Is(err, ErrWrongTokenType) {
		t.Errorf("err = %v, want ErrWrongTokenType", err)
	}
}

func TestGenerateTokenPair_VersionAndRefreshID(t *testing.T) {
	svc := newTestJWT()
	user := testUser()
	user.TokenVersion = 9

	first, _ := svc.GenerateTokenPair(user)
	second, _ := svc.GenerateTokenPair(user)

	access, err := svc.ValidateToken(first.AccessToken)
	if err != nil {
		t.Fatalf("ValidateToken: %v", err)
	}
	refresh, err := svc.ValidateRefreshToken(first.RefreshToken)
	if err != nil {
		t.Fatalf("ValidateRefreshToken: %v", err)
	}
	if access.TokenVersion != 9 || refresh.TokenVersion != 9 {
		t.Errorf("token versions = %d, %d; want 9, 9", access.TokenVersion, refresh.TokenVersion)
	}
	if first.RefreshID == "" || refresh.ID != first.RefreshID {
		t.Errorf("refresh id = %q, claim = %q; want equal and not empty", first.RefreshID, refresh.ID)
	}
	if first.RefreshID == second.RefreshID {
		t.Error("two pairs share a refresh token id")
	}
	if first.RefreshExpiresAt.IsZero() {
		t.Error("RefreshExpiresAt is not set")
	}
}
