package apps

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"

	"justapps-backend/functions/httperror"
	"justapps-backend/functions/serviceaccounts"
	"justapps-backend/pkg/audit"
	"justapps-backend/pkg/models"
	"justapps-backend/pkg/permissions"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/uptrace/bun"
)

const maxServiceAccountName = 64

// Lifetimes a service account token may have; 0 means it does not expire.
var serviceAccountLifetimes = map[int]time.Duration{0: 0, 30: 30 * 24 * time.Hour, 90: 90 * 24 * time.Hour, 365: 365 * 24 * time.Hour}

type serviceAccountRequest struct {
	Name          *string `json:"name"`
	Access        *string `json:"access"`
	ExpiresInDays *int    `json:"expiresInDays"`
	Disabled      *bool   `json:"disabled"`
}

// Service accounts grant access to a Space, so the same people who may
// invite members may manage them.
func loadServiceAccountSpace(c *gin.Context, db *bun.DB) (models.PrivateSpace, uuid.UUID, bool) {
	space, ok := loadSpace(c, db, true, permissions.ManageSpaceMembers)
	if !ok {
		return space, uuid.Nil, false
	}
	userID, _, _ := getViewerContext(c)
	return space, userID, true
}

func loadServiceAccount(c *gin.Context, db *bun.DB, spaceID uuid.UUID) (models.SpaceServiceAccount, bool) {
	var account models.SpaceServiceAccount
	id, err := uuid.Parse(c.Param("accountId"))
	if err == nil {
		err = db.NewSelect().Model(&account).Where("id = ? AND space_id = ?", id, spaceID).Scan(c.Request.Context())
	}
	if err != nil {
		httperror.StatusNotFound(c, "Service Account nicht gefunden", err)
		return account, false
	}
	return account, true
}

func validServiceAccountName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" || len([]rune(name)) > maxServiceAccountName {
		return "", fmt.Errorf("bitte einen Namen mit maximal %d Zeichen angeben", maxServiceAccountName)
	}
	for _, character := range name {
		if unicode.IsControl(character) {
			return "", errors.New("der Name enthält ungültige Zeichen")
		}
	}
	return name, nil
}

func validServiceAccountAccess(access string) bool {
	return access == models.ServiceAccountPull || access == models.ServiceAccountPush
}

func serviceAccountExpiry(days int, now time.Time) (*time.Time, error) {
	lifetime, ok := serviceAccountLifetimes[days]
	if !ok {
		return nil, errors.New("die Gültigkeit muss 30, 90 oder 365 Tage betragen oder unbegrenzt sein")
	}
	if lifetime == 0 {
		return nil, nil
	}
	expires := now.Add(lifetime)
	return &expires, nil
}

func serviceAccountNameTaken(c *gin.Context, db *bun.DB, spaceID uuid.UUID, name string, except uuid.UUID) (bool, error) {
	query := db.NewSelect().Model((*models.SpaceServiceAccount)(nil)).Where("space_id = ? AND lower(name) = lower(?)", spaceID, name)
	if except != uuid.Nil {
		query = query.Where("id <> ?", except)
	}
	return query.Exists(c.Request.Context())
}

// ListSpaceServiceAccounts lists a Space's service accounts without tokens.
func ListSpaceServiceAccounts(c *gin.Context, db *bun.DB) {
	space, _, ok := loadServiceAccountSpace(c, db)
	if !ok {
		return
	}
	accounts := make([]models.SpaceServiceAccount, 0)
	if err := db.NewSelect().Model(&accounts).Where("space_id = ?", space.ID).OrderExpr("lower(name) ASC").Scan(c.Request.Context()); err != nil {
		httperror.InternalServerError(c, "Service Accounts konnten nicht geladen werden", err)
		return
	}
	c.JSON(http.StatusOK, accounts)
}

// CreateSpaceServiceAccount creates an account and returns its token once.
func CreateSpaceServiceAccount(c *gin.Context, db *bun.DB) {
	space, userID, ok := loadServiceAccountSpace(c, db)
	if !ok {
		return
	}
	var request serviceAccountRequest
	if err := c.ShouldBindJSON(&request); err != nil || request.Name == nil {
		httperror.StatusBadRequest(c, "Name fehlt", err)
		return
	}
	name, err := validServiceAccountName(*request.Name)
	if err != nil {
		httperror.StatusBadRequest(c, err.Error(), err)
		return
	}
	access := models.ServiceAccountPull
	if request.Access != nil {
		access = *request.Access
	}
	if !validServiceAccountAccess(access) {
		httperror.StatusBadRequest(c, "Zugriff muss pull oder push sein", errors.New("invalid access"))
		return
	}
	days := 365
	if request.ExpiresInDays != nil {
		days = *request.ExpiresInDays
	}
	now := time.Now().UTC()
	expiresAt, err := serviceAccountExpiry(days, now)
	if err != nil {
		httperror.StatusBadRequest(c, err.Error(), err)
		return
	}
	if taken, err := serviceAccountNameTaken(c, db, space.ID, name, uuid.Nil); err != nil {
		httperror.InternalServerError(c, "Service Account konnte nicht angelegt werden", err)
		return
	} else if taken {
		httperror.StatusConflict(c, "In diesem Space gibt es bereits einen Service Account mit diesem Namen", errors.New("name taken"))
		return
	}
	token, hash, preview, err := serviceaccounts.NewToken()
	if err != nil {
		httperror.InternalServerError(c, "Token konnte nicht erzeugt werden", err)
		return
	}
	account := models.SpaceServiceAccount{
		ID: uuid.New(), SpaceID: space.ID, Name: name, Access: access,
		TokenHash: hash, TokenPrefix: preview, ExpiresAt: expiresAt,
		CreatedBy: userID, CreatedAt: now, UpdatedAt: now,
	}
	if _, err := db.NewInsert().Model(&account).Exec(c.Request.Context()); err != nil {
		httperror.InternalServerError(c, "Service Account konnte nicht angelegt werden", err)
		return
	}
	audit.WriteAudit(c.Request.Context(), db, userID.String(), "space.service_account.create", fmt.Sprintf("created service account %s (%s, %s) in space %s", account.ID, name, access, space.ID))
	c.JSON(http.StatusCreated, gin.H{"serviceAccount": account, "token": token})
}

// UpdateSpaceServiceAccount renames, changes access or (de)activates an account.
func UpdateSpaceServiceAccount(c *gin.Context, db *bun.DB) {
	space, userID, ok := loadServiceAccountSpace(c, db)
	if !ok {
		return
	}
	account, ok := loadServiceAccount(c, db, space.ID)
	if !ok {
		return
	}
	var request serviceAccountRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		httperror.StatusBadRequest(c, "Ungültige Anfrage", err)
		return
	}
	columns := []string{"updated_at"}
	if request.Name != nil {
		name, err := validServiceAccountName(*request.Name)
		if err != nil {
			httperror.StatusBadRequest(c, err.Error(), err)
			return
		}
		if taken, err := serviceAccountNameTaken(c, db, space.ID, name, account.ID); err != nil {
			httperror.InternalServerError(c, "Service Account konnte nicht gespeichert werden", err)
			return
		} else if taken {
			httperror.StatusConflict(c, "In diesem Space gibt es bereits einen Service Account mit diesem Namen", errors.New("name taken"))
			return
		}
		account.Name = name
		columns = append(columns, "name")
	}
	if request.Access != nil {
		if !validServiceAccountAccess(*request.Access) {
			httperror.StatusBadRequest(c, "Zugriff muss pull oder push sein", errors.New("invalid access"))
			return
		}
		account.Access = *request.Access
		columns = append(columns, "access")
	}
	if request.Disabled != nil {
		account.Disabled = *request.Disabled
		columns = append(columns, "disabled")
	}
	account.UpdatedAt = time.Now().UTC()
	if _, err := db.NewUpdate().Model(&account).Column(columns...).WherePK().Exec(c.Request.Context()); err != nil {
		httperror.InternalServerError(c, "Service Account konnte nicht gespeichert werden", err)
		return
	}
	audit.WriteAudit(c.Request.Context(), db, userID.String(), "space.service_account.update", fmt.Sprintf("updated service account %s in space %s: access=%s disabled=%t", account.ID, space.ID, account.Access, account.Disabled))
	c.JSON(http.StatusOK, account)
}

// RotateSpaceServiceAccount replaces the token; the old one stops working
// immediately.
func RotateSpaceServiceAccount(c *gin.Context, db *bun.DB) {
	space, userID, ok := loadServiceAccountSpace(c, db)
	if !ok {
		return
	}
	account, ok := loadServiceAccount(c, db, space.ID)
	if !ok {
		return
	}
	var request serviceAccountRequest
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&request); err != nil {
			httperror.StatusBadRequest(c, "Ungültige Anfrage", err)
			return
		}
	}
	days := 365
	if request.ExpiresInDays != nil {
		days = *request.ExpiresInDays
	}
	now := time.Now().UTC()
	expiresAt, err := serviceAccountExpiry(days, now)
	if err != nil {
		httperror.StatusBadRequest(c, err.Error(), err)
		return
	}
	token, hash, preview, err := serviceaccounts.NewToken()
	if err != nil {
		httperror.InternalServerError(c, "Token konnte nicht erzeugt werden", err)
		return
	}
	account.TokenHash, account.TokenPrefix, account.ExpiresAt = hash, preview, expiresAt
	account.RotatedAt, account.UpdatedAt, account.LastUsedAt = &now, now, nil
	if _, err := db.NewUpdate().Model(&account).Column("token_hash", "token_prefix", "expires_at", "rotated_at", "updated_at", "last_used_at").WherePK().Exec(c.Request.Context()); err != nil {
		httperror.InternalServerError(c, "Token konnte nicht erneuert werden", err)
		return
	}
	audit.WriteAudit(c.Request.Context(), db, userID.String(), "space.service_account.rotate", fmt.Sprintf("rotated token of service account %s in space %s", account.ID, space.ID))
	c.JSON(http.StatusOK, gin.H{"serviceAccount": account, "token": token})
}

// DeleteSpaceServiceAccount deletes an account and its token.
func DeleteSpaceServiceAccount(c *gin.Context, db *bun.DB) {
	space, userID, ok := loadServiceAccountSpace(c, db)
	if !ok {
		return
	}
	account, ok := loadServiceAccount(c, db, space.ID)
	if !ok {
		return
	}
	if _, err := db.NewDelete().Model(&account).WherePK().Exec(c.Request.Context()); err != nil {
		httperror.InternalServerError(c, "Service Account konnte nicht gelöscht werden", err)
		return
	}
	audit.WriteAudit(c.Request.Context(), db, userID.String(), "space.service_account.delete", fmt.Sprintf("deleted service account %s (%s) in space %s", account.ID, account.Name, space.ID))
	c.Status(http.StatusNoContent)
}
