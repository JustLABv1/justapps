package middlewares

import (
	"encoding/base64"
	"net/http"
	"strings"

	"justapps-backend/functions/auth"

	"github.com/gin-gonic/gin"
	"github.com/uptrace/bun"
)

// HelmRealm is the realm Helm clients see in Basic auth challenges.
const HelmRealm = `Basic realm="JustApps Helm"`

// HelmAuth authenticates Helm clients. Helm sends credentials as HTTP Basic
// auth (`helm repo add --username --password`); the password is a JustApps
// access token and the username is ignored. Bearer tokens and the session
// cookie work as well. Anonymous requests pass through, so handlers decide
// what an anonymous client may see. Invalid credentials are rejected instead
// of being treated as anonymous, so a typo does not silently hide charts.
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
			if token == "" || !populateOptionalAuthContext(c, db, token) {
				c.Header("WWW-Authenticate", HelmRealm)
				c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Ungültige Zugangsdaten. Verwenden Sie ein JustApps-Zugriffstoken als Passwort."})
				return
			}
			c.Next()
			return
		}

		if tokenString := auth.TokenFromRequest(c); tokenString != "" {
			if !populateOptionalAuthContext(c, db, tokenString) && header != "" {
				c.Header("WWW-Authenticate", HelmRealm)
				c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Ungültiges Zugriffstoken"})
				return
			}
		}
		c.Next()
	}
}
