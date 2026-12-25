package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// refreshSecretLabel is the fixed message used to derive the refresh-token
// signing key from the access-token secret when no separate one is configured.
const refreshSecretLabel = "pgpulse refresh token signing key v1"

// ErrWrongTokenType is returned when an access token is presented where a
// refresh token is expected.
var ErrWrongTokenType = errors.New("wrong token type")

// TokenType distinguishes access tokens from refresh tokens.
type TokenType string

const (
	TokenAccess  TokenType = "access"
	TokenRefresh TokenType = "refresh"
)

// Claims are the JWT payload for PGPulse tokens.
type Claims struct {
	jwt.RegisteredClaims
	UserID      int64     `json:"uid"`
	Username    string    `json:"usr"`
	Role        string    `json:"role"`
	Type        TokenType `json:"type"`
	Permissions []string  `json:"perms,omitempty"`
	// TokenVersion is the user's token_version when the token was issued.
	// A token whose version differs from the stored one has been revoked.
	TokenVersion int64 `json:"tv"`
}

// TokenPair holds the access and refresh tokens returned on login.
type TokenPair struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"` // seconds until access token expires

	// RefreshID is the refresh token's unique id (the jti claim). The caller
	// records it so the token can be used exactly once.
	RefreshID string `json:"-"`
	// RefreshExpiresAt is when the refresh token expires.
	RefreshExpiresAt time.Time `json:"-"`
}

// JWTService handles token generation and validation.
type JWTService struct {
	secret          []byte
	refreshSecret   []byte
	accessTokenTTL  time.Duration
	refreshTokenTTL time.Duration
}

// NewJWTService creates a JWTService with the given signing secrets and TTLs.
// Refresh tokens are never signed with the access-token secret: when
// refreshSecret is empty or equal to secret, a separate key is derived from
// secret, so an access token cannot pass as a refresh token.
func NewJWTService(secret, refreshSecret string, accessTTL, refreshTTL time.Duration) *JWTService {
	refreshKey := []byte(refreshSecret)
	if refreshSecret == "" || refreshSecret == secret {
		refreshKey = DeriveRefreshSecret(secret)
	}
	return &JWTService{
		secret:          []byte(secret),
		refreshSecret:   refreshKey,
		accessTokenTTL:  accessTTL,
		refreshTokenTTL: refreshTTL,
	}
}

// DeriveRefreshSecret returns the refresh-token signing key derived from the
// access-token secret: HMAC-SHA256 keyed with the secret over a fixed label.
func DeriveRefreshSecret(secret string) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(refreshSecretLabel))
	return mac.Sum(nil)
}

// AccessTokenTTL returns the configured access token lifetime.
func (s *JWTService) AccessTokenTTL() time.Duration { return s.accessTokenTTL }

// GenerateTokenPair creates both an access token and a refresh token for a user.
func (s *JWTService) GenerateTokenPair(user *User) (*TokenPair, error) {
	now := time.Now()

	accessToken, err := s.generateToken(user, TokenAccess, "", now, s.accessTokenTTL)
	if err != nil {
		return nil, fmt.Errorf("generate access token: %w", err)
	}

	refreshID, err := newTokenID()
	if err != nil {
		return nil, fmt.Errorf("generate refresh token id: %w", err)
	}
	refreshToken, err := s.generateToken(user, TokenRefresh, refreshID, now, s.refreshTokenTTL)
	if err != nil {
		return nil, fmt.Errorf("generate refresh token: %w", err)
	}

	return &TokenPair{
		AccessToken:      accessToken,
		RefreshToken:     refreshToken,
		ExpiresIn:        int64(s.accessTokenTTL.Seconds()),
		RefreshID:        refreshID,
		RefreshExpiresAt: now.Add(s.refreshTokenTTL),
	}, nil
}

// GenerateAccessToken creates a new access token only.
func (s *JWTService) GenerateAccessToken(user *User) (string, error) {
	return s.generateToken(user, TokenAccess, "", time.Now(), s.accessTokenTTL)
}

// newTokenID returns a random 128-bit token id in hex.
func newTokenID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func (s *JWTService) generateToken(user *User, tokenType TokenType, id string, now time.Time, ttl time.Duration) (string, error) {
	claims := Claims{
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        id,
			Issuer:    "pgpulse",
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
		},
		UserID:       user.ID,
		Username:     user.Username,
		Role:         user.Role,
		Type:         tokenType,
		Permissions:  PermissionsForRole(Role(user.Role)),
		TokenVersion: user.TokenVersion,
	}
	// Use refresh secret for refresh tokens, access secret for access tokens.
	secret := s.secret
	if tokenType == TokenRefresh {
		secret = s.refreshSecret
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString(secret)
}

// ValidateToken parses and validates a JWT string. Returns claims on success.
func (s *JWTService) ValidateToken(tokenString string) (*Claims, error) {
	token, err := jwt.ParseWithClaims(tokenString, &Claims{}, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
		}
		return s.secret, nil
	})
	if err != nil {
		return nil, fmt.Errorf("parse token: %w", err)
	}

	claims, ok := token.Claims.(*Claims)
	if !ok || !token.Valid {
		return nil, fmt.Errorf("invalid token claims")
	}

	return claims, nil
}

// ValidateRefreshToken parses and validates a refresh JWT using the refresh
// secret. It rejects any token that is not of type refresh or has no id.
func (s *JWTService) ValidateRefreshToken(tokenString string) (*Claims, error) {
	token, err := jwt.ParseWithClaims(tokenString, &Claims{}, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
		}
		return s.refreshSecret, nil
	})
	if err != nil {
		return nil, fmt.Errorf("parse refresh token: %w", err)
	}

	claims, ok := token.Claims.(*Claims)
	if !ok || !token.Valid {
		return nil, fmt.Errorf("invalid refresh token claims")
	}
	if claims.Type != TokenRefresh {
		return nil, fmt.Errorf("refresh token: %w", ErrWrongTokenType)
	}
	if claims.ID == "" {
		return nil, fmt.Errorf("refresh token has no id")
	}

	return claims, nil
}
