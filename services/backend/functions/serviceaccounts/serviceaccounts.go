// Package serviceaccounts issues and checks the tokens of Space service
// accounts. Tokens are random, carry a fixed prefix so they can be told apart
// from user JWTs, and are stored only as a SHA-256 hash.
package serviceaccounts

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"justapps-backend/pkg/models"

	"github.com/uptrace/bun"
)

// TokenPrefix marks a service account token.
const TokenPrefix = "jasa_"

const (
	previewLength   = len(TokenPrefix) + 6
	lastUsedRefresh = 5 * time.Minute
)

var ErrInvalidToken = errors.New("invalid service account token")

// IsToken reports whether value looks like a service account token.
func IsToken(value string) bool {
	return strings.HasPrefix(strings.TrimSpace(value), TokenPrefix)
}

// NewToken returns a fresh token, its hash and the preview that may be shown
// again later.
func NewToken() (token, hash, preview string, err error) {
	secret := make([]byte, 32)
	if _, err = rand.Read(secret); err != nil {
		return "", "", "", err
	}
	token = TokenPrefix + base64.RawURLEncoding.EncodeToString(secret)
	return token, Hash(token), token[:previewLength], nil
}

// Hash returns the stored form of a token.
func Hash(token string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(sum[:])
}

// Authenticate resolves a token to an active service account.
func Authenticate(ctx context.Context, db bun.IDB, token string) (models.SpaceServiceAccount, error) {
	var account models.SpaceServiceAccount
	if !IsToken(token) {
		return account, ErrInvalidToken
	}
	err := db.NewSelect().Model(&account).Where("token_hash = ?", Hash(token)).Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return account, ErrInvalidToken
	}
	if err != nil {
		return account, err
	}
	now := time.Now().UTC()
	if account.Disabled || (account.ExpiresAt != nil && !account.ExpiresAt.After(now)) {
		return account, ErrInvalidToken
	}
	if account.LastUsedAt == nil || now.Sub(*account.LastUsedAt) > lastUsedRefresh {
		account.LastUsedAt = &now
		_, _ = db.NewUpdate().Model((*models.SpaceServiceAccount)(nil)).Set("last_used_at = ?", now).Where("id = ?", account.ID).Exec(ctx)
	}
	return account, nil
}
