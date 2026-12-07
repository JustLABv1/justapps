package middlewares

import (
	"encoding/base64"
	"errors"
	"net/http"
	"strings"

	"justapps-backend/functions/auth"
	"justapps-backend/functions/serviceaccounts"

	"github.com/gin-gonic/gin"
	log "github.com/sirupsen/logrus"
	"github.com/uptrace/bun"
)

// HelmRealm is the realm Helm clients see in Basic auth challenges.
const HelmRealm = `Basic realm="JustApps Helm"`

// HelmServiceAccountKey holds the authenticated models.SpaceServiceAccount.
// Service accounts never get a user_id, so they cannot reach any other API.
const HelmServiceAccountKey = "helm_service_account"

// HelmAuth authenticates Helm clients. Helm sends credentials as HTTP Basic
// auth (`helm repo add --username --password`); the password is a JustApps
// access token or a Space service account token and the username is ignored.
// Bearer tokens and the session cookie work as well. Anonymous requests pass
// through, so handlers decide what an anonymous client may see. Invalid
// credentials are rejected instead of being treated as anonymous, so a typo
// does not silently hide charts.
func HelmAuth(db *bun.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		header := strings.TrimSpace(c.GetHeader("Authorization"))
		if len(header) > 6 && strings.EqualFold(header[:6], "basic ") {
			decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(header[6:]))
			token := ""
			if err == nil {
				if _, password, ok := strings.Cut(string(decoded), ":"); ok {
					token = strings.TrimSpace(password)
				}
			}
			if serviceaccounts.IsToken(token) {
				authenticateHelmServiceAccount(c, db, token)
				return
			}
			if token == "" || !populateOptionalAuthContext(c, db, token) {
				c.Header("WWW-Authenticate", HelmRealm)
				c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Ungültige Zugangsdaten. Verwenden Sie ein JustApps-Zugriffstoken als Passwort."})
				return
			}
			c.Next()
			return
		}

		if tokenString := auth.TokenFromRequest(c); tokenString != "" {
			if cleaned := auth.CleanToken(tokenString); serviceaccounts.IsToken(cleaned) {
				authenticateHelmServiceAccount(c, db, cleaned)
				return
			}
			if !populateOptionalAuthContext(c, db, tokenString) && header != "" {
				c.Header("WWW-Authenticate", HelmRealm)
				c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Ungültiges Zugriffstoken"})
				return
			}
		}
		c.Next()
	}
}

func authenticateHelmServiceAccount(c *gin.Context, db *bun.DB, token string) {
	account, err := serviceaccounts.Authenticate(c.Request.Context(), db, token)
	if err != nil {
		if !errors.Is(err, serviceaccounts.ErrInvalidToken) {
			log.WithError(err).Warn("Helm: service account lookup failed")
		}
		c.Header("WWW-Authenticate", HelmRealm)
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Ungültiges, deaktiviertes oder abgelaufenes Service-Account-Token"})
		return
	}
	c.Set(HelmServiceAccountKey, account)
	c.Next()
}
