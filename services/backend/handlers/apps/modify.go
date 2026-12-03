package apps

import (
	"context"
	"errors"
	"fmt"
	"justapps-backend/pkg/appaccess"
	"strings"
	"time"

	aifunc "justapps-backend/functions/ai"
	"justapps-backend/functions/appupdates"
	"justapps-backend/functions/helmcharts"
	"justapps-backend/functions/httperror"
	"justapps-backend/pkg/audit"
	"justapps-backend/pkg/models"
	"justapps-backend/pkg/permissions"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	log "github.com/sirupsen/logrus"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/driver/pgdriver"
)

func CreateApp(c *gin.Context, db *bun.DB) {
	// 1. Get User ID from Context (set by Auth middleware)
	userIDVal, exists := c.Get("user_id")
	if !exists {
		httperror.Unauthorized(c, "User ID not found in context", errors.New("unauthorized"))
		return
	}

	var userID uuid.UUID
	var ok bool

	// Handle both string and uuid.UUID types
	if userID, ok = userIDVal.(uuid.UUID); !ok {
		// Try string
		if idStr, okStr := userIDVal.(string); okStr {
			var err error
			userID, err = uuid.Parse(idStr)
			if err != nil {
				httperror.InternalServerError(c, "Invalid User ID format", err)
				return
			}
		} else {
			httperror.InternalServerError(c, "Invalid User ID type in context", errors.New("invalid type"))
			return
		}
	}

	// 2. Check user permissions from DB (Source of Truth)
	var user models.Users
	var err error
	err = db.NewSelect().Model(&user).Where("id = ?", userID).Scan(c)
	if err != nil {
		httperror.InternalServerError(c, "Error checking user permissions", err)
		return
	}

	// 3. Verify Submission Rights
	// - Admins can always submit
	// - Users can submit if CanSubmitApps is true
	if user.Role != "admin" && !user.CanSubmitApps {
		httperror.Forbidden(c, "You are not allowed to submit apps", errors.New("submission disabled for user"))
		return
	}

	var app models.Apps
	if err := c.ShouldBindJSON(&app); err != nil {
		httperror.StatusBadRequest(c, "Invalid input", err)
		return
	}
	if app.SpaceID != nil {
		allowed, err := appaccess.HasSpace(c, db, app.SpaceID.String(), userID.String())
		if err != nil {
			httperror.InternalServerError(c, "Space-Zugriff konnte nicht geprüft werden", err)
			return
		}
		if !allowed {
			httperror.Forbidden(c, "Kein Zugriff auf diesen Space", errors.New("space membership required"))
			return
		}
	}
	normalizeAppModelStatus(&app)
	normalizeAppDetailFields(&app)
	normalizeAppBanner(&app)
	if user.Role != "admin" {
		app.IsFeatured = false
	}

	// 4. Set Metadata
	// If ID is provided, we use it (after validation/sanitization could be added),
	// otherwise generate a new one.
	if app.ID == "" {
		app.ID = uuid.New().String()
	}
	now := time.Now()
	app.CreatedAt = now
	app.UpdatedAt = now
	app.OwnerID = userID // Assign ownership

	// Default status for new apps
	if user.Role != "admin" {
		app.IsLocked = false // Or true if approval is needed? Currently false.
	}

	insertQuery := db.NewInsert().
		Model(&app).
		Column(
			"id", "name", "description", "categories", "live_url", "repo_url",
			"repositories", "custom_links",
			"helm_repo", "docker_repo", "docs_url", "icon", "tech_stack",
			"license", "markdown_content", "custom_fields", "status",
			"custom_docker_command", "custom_compose_command", "custom_helm_command",
			"custom_docker_note", "custom_compose_note", "custom_helm_note", "custom_helm_values",
			"has_deployment_assistant", "show_docker", "show_compose", "show_helm",
			"tags", "collections", "live_demos",
			"is_reuse", "reuse_requirements",
			"banner_text", "banner_type", "banner_color", "banner_title",
			"deployment_variants", "version", "changelog",
			"skip_link_probe",
			"is_hidden", "space_id",
			"owner_id", "created_at", "updated_at",
		).
		Value("has_deployment_assistant", "?", app.HasDeploymentAssistant).
		Value("show_docker", "?", app.ShowDocker).
		Value("show_compose", "?", app.ShowCompose).
		Value("show_helm", "?", app.ShowHelm)

	if user.Role == "admin" {
		insertQuery.Column("is_locked", "is_featured")
	}

	_, err = insertQuery.Exec(c)
	if err != nil {
		var pgErr pgdriver.Error
		if errors.As(err, &pgErr) && pgErr.Field('C') == "23505" && pgErr.Field('n') == "apps_pkey" {
			httperror.StatusConflict(c, "Diese technische ID ist bereits vergeben. Ändere den Namen oder die ID.", err)
			return
		}
		httperror.InternalServerError(c, "Error creating app", err)
		return
	}

	audit.WriteAudit(c.Request.Context(), db, userID.String(), "app.create", fmt.Sprintf("created app %s (%s)", app.Name, app.ID))
	if err := aifunc.ReindexApp(c.Request.Context(), db, app.ID); err != nil {
		log.WithError(err).WithField("appID", app.ID).Warn("Failed to refresh AI knowledge index after app create")
	}
	c.JSON(201, app)
}

func UpdateApp(c *gin.Context, db *bun.DB) {
	id := c.Param("id")

	// Get User ID
	userIDVal, exists := c.Get("user_id")
	if !exists {
		httperror.Unauthorized(c, "User ID not found", nil)
		return
	}

	var userID uuid.UUID
	var ok bool

	// Handle both string and uuid.UUID types
	if userID, ok = userIDVal.(uuid.UUID); !ok {
		// Try string
		if idStr, okStr := userIDVal.(string); okStr {
			var err error
			userID, err = uuid.Parse(idStr)
			if err != nil {
				httperror.InternalServerError(c, "Invalid User ID format", err)
				return
			}
		} else {
			httperror.InternalServerError(c, "Invalid User ID type in context", errors.New("invalid type"))
			return
		}
	}

	userRole := c.GetString("role") // Auth middleware sets this

	// Verify App Existence
	var existingApp models.Apps
	err := db.NewSelect().Model(&existingApp).Where("id = ?", id).Scan(c)
	if err != nil {
		httperror.StatusNotFound(c, "App not found", err)
		return
	}

	if !ensurePrivateAppAccess(c, db, existingApp) {
		return
	}
	// Verify Ownership / Permissions
	isOwner := existingApp.OwnerID == userID
	isAdmin := userRole == "admin"
	canModerateApps := permissions.Has(userRole, permissions.EditApps)
	isEditor := false
	if !canModerateApps && !isOwner {
		isEditor, err = isEditorForApp(c.Request.Context(), db, id, userID)
		if err != nil {
			httperror.InternalServerError(c, "Error checking app editor permissions", err)
			return
		}
	}

	if !canModerateApps {
		if !isOwner && !isEditor {
			httperror.Forbidden(c, "You do not have permission to edit this app", errors.New("not owner or editor"))
			return
		}
		if existingApp.IsLocked {
			httperror.Forbidden(c, "This app is locked and cannot be edited", errors.New("app locked"))
			return
		}
	}

	var app models.Apps
	if err := c.ShouldBindJSON(&app); err != nil {
		httperror.StatusBadRequest(c, "Invalid input", err)
		return
	}
	normalizeAppModelStatus(&app)
	normalizeAppDetailFields(&app)
	normalizeAppBanner(&app)
	if !isAdmin {
		app.IsFeatured = existingApp.IsFeatured
	}
	app.SpaceID = existingApp.SpaceID
	app.ID = id
	app.CreatedAt = existingApp.CreatedAt
	app.UpdatedAt = time.Now()

	// Update query
	query := db.NewUpdate().
		Model(&app).
		Where("id = ?", id).
		Column(
			"name", "description", "categories", "live_url", "repo_url",
			"repositories", "custom_links",
			"helm_repo", "docker_repo", "docs_url", "icon", "tech_stack",
			"license", "markdown_content", "custom_fields", "status",
			"custom_docker_command", "custom_compose_command", "custom_helm_command",
			"custom_docker_note", "custom_compose_note", "custom_helm_note", "custom_helm_values",
			"has_deployment_assistant", "show_docker", "show_compose", "show_helm",
			"tags", "collections", "live_demos", "updated_at",
			"is_reuse", "reuse_requirements",
			"banner_text", "banner_type", "banner_color", "banner_title",
			"deployment_variants", "version", "changelog",
			"skip_link_probe",
			"is_hidden",
		)

	// Admin can also update admin-only fields if they are sent?
	// For now, let's keep it consistent. If we want admins to change ownership or lock status, we'd need to add those columns.
	// But `app` from BindJSON might contain them if we aren't careful?
	// The struct tags control JSON binding.
	// If the frontend sends `isLocked`, and we add it to the column list, it would update.
	// Let's allow admins to update `isLocked` and users to ONLY update content.

	if isAdmin {
		query.Column("is_locked", "is_featured")
	}

	_, err = query.Exec(c)
	if err != nil {
		log.Errorf("Database error during app update (ID: %s): %v", id, err)
		httperror.InternalServerError(c, "Error updating app", err)
		return
	}

	audit.WriteAudit(c.Request.Context(), db, userID.String(), "app.update", fmt.Sprintf("updated app %s (%s)", app.Name, app.ID))
	recordAppChange(c.Request.Context(), db, existingApp, app, userID)
	if err := aifunc.ReindexApp(c.Request.Context(), db, app.ID); err != nil {
		log.WithError(err).WithField("appID", id).Warn("Failed to refresh AI knowledge index after app update")
	}
	c.JSON(200, app)
}

func SetAppVisibility(c *gin.Context, db *bun.DB) {
	id := c.Param("id")
	viewerID, viewerRole, ok := getRequiredViewerContext(c)
	if !ok {
		return
	}

	var app models.Apps
	if err := db.NewSelect().Model(&app).Where("id = ?", id).Scan(c); err != nil {
		httperror.StatusNotFound(c, "App not found", err)
		return
	}

	if !ensurePrivateAppAccess(c, db, app) {
		return
	}
	canModerateApps := permissions.Has(viewerRole, permissions.EditApps)
	isOwner := app.OwnerID == viewerID
	isEditor := false
	var err error
	if !canModerateApps && !isOwner {
		isEditor, err = isEditorForApp(c.Request.Context(), db, id, viewerID)
		if err != nil {
			httperror.InternalServerError(c, "Error checking app editor permissions", err)
			return
		}
	}
	if !canModerateApps && !isOwner && !isEditor {
		httperror.Forbidden(c, "You do not have permission to edit this app", errors.New("not owner or editor"))
		return
	}
	if !canModerateApps && app.IsLocked {
		httperror.Forbidden(c, "This app is locked and cannot be edited", errors.New("app locked"))
		return
	}

	var body struct {
		IsHidden *bool `json:"isHidden" binding:"required"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || body.IsHidden == nil {
		httperror.StatusBadRequest(c, "isHidden is required", err)
		return
	}

	now := time.Now()
	if _, err := db.NewUpdate().
		Model((*models.Apps)(nil)).
		Set("is_hidden = ?", *body.IsHidden).
		Set("updated_at = ?", now).
		Where("id = ?", id).
		Exec(c.Request.Context()); err != nil {
		httperror.InternalServerError(c, "Error updating app visibility", err)
		return
	}

	action := "made visible"
	if *body.IsHidden {
		action = "hidden"
	}
	audit.WriteAudit(c.Request.Context(), db, viewerID.String(), "app.visibility.update", fmt.Sprintf("%s app %s", action, id))
	c.JSON(200, gin.H{"id": id, "isHidden": *body.IsHidden, "updatedAt": now})
}

func DeleteApp(c *gin.Context, db *bun.DB) {
	id := c.Param("id")

	userIDVal, exists := c.Get("user_id")
	if !exists {
		httperror.Unauthorized(c, "User ID not found in context", errors.New("unauthorized"))
		return
	}

	var userID uuid.UUID
	var ok bool

	// Handle both string and uuid.UUID types
	if userID, ok = userIDVal.(uuid.UUID); !ok {
		// Try string
		if idStr, okStr := userIDVal.(string); okStr {
			var err error
			userID, err = uuid.Parse(idStr)
			if err != nil {
				httperror.InternalServerError(c, "Invalid User ID format", err)
				return
			}
		} else {
			httperror.InternalServerError(c, "Invalid User ID type in context", errors.New("invalid type"))
			return
		}
	}

	userRole := c.GetString("role")

	// Check permissions
	var existingApp models.Apps
	err := db.NewSelect().Model(&existingApp).Where("id = ?", id).Scan(c)
	if err != nil {
		httperror.StatusNotFound(c, "App not found", err)
		return
	}

	if !ensurePrivateAppAccess(c, db, existingApp) {
		return
	}
	isOwner := existingApp.OwnerID == userID
	canModerateApps := permissions.Has(userRole, permissions.DeleteApps)

	if !canModerateApps {
		if !isOwner {
			httperror.Forbidden(c, "You do not have permission to delete this app", errors.New("not owner"))
			return
		}
		if existingApp.IsLocked {
			httperror.Forbidden(c, "This app is locked and cannot be deleted", errors.New("app locked"))
			return
		}
	}

	// Chart rows go with the app (ON DELETE CASCADE); their files do not.
	helmcharts.RemoveAppChartFiles(c.Request.Context(), db, id)

	_, err = db.NewDelete().Model((*models.Apps)(nil)).Where("id = ?", id).Exec(c)
	if err != nil {
		httperror.InternalServerError(c, "Error deleting app", err)
		return
	}

	audit.WriteAudit(c.Request.Context(), db, userID.String(), "app.delete", fmt.Sprintf("deleted app %s", id))
	if err := aifunc.DeleteAppChunks(c.Request.Context(), db, id); err != nil {
		log.WithError(err).WithField("appID", id).Warn("Failed to delete AI knowledge chunks after app delete")
	}
	c.Status(204)
}

// TransferApp transfers ownership of an app to another user. Admin-only.
func TransferApp(c *gin.Context, db *bun.DB) {
	id := c.Param("id")

	var body struct {
		NewOwnerID string `json:"newOwnerId" binding:"required"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		httperror.StatusBadRequest(c, "newOwnerId is required", err)
		return
	}

	newOwnerUUID, err := uuid.Parse(body.NewOwnerID)
	if err != nil {
		httperror.StatusBadRequest(c, "Invalid newOwnerId format", err)
		return
	}

	// Ensure the target user exists and is not disabled
	var newOwner models.Users
	if err := db.NewSelect().Model(&newOwner).Where("id = ?", newOwnerUUID).Scan(c); err != nil {
		httperror.StatusNotFound(c, "Target user not found", err)
		return
	}
	if newOwner.Disabled {
		httperror.Forbidden(c, "Target user is disabled", errors.New("user disabled"))
		return
	}

	// Ensure the app exists
	var app models.Apps
	err = db.NewSelect().Model(&app).Where("a.id = ?", id).Scan(c)
	if err != nil {
		httperror.StatusNotFound(c, "App not found", err)
		return
	}

	if !ensurePrivateAppAccess(c, db, app) {
		return
	}
	_, err = db.NewUpdate().
		TableExpr("apps").
		Set("owner_id = ?", newOwnerUUID).
		Where("id = ?", id).
		Exec(c)
	if err != nil {
		httperror.InternalServerError(c, "Error transferring app", err)
		return
	}

	_, _ = db.NewDelete().Model((*models.AppEditor)(nil)).
		Where("app_id = ?", id).
		Where("user_id = ?", newOwnerUUID).
		Exec(c.Request.Context())

	c.JSON(200, gin.H{"message": "App transferred successfully"})
}

// recordAppChange keeps what a save changed, for the weekly summary. A save
// that only touched platform settings is not recorded. Failing to record it
// never fails the save.
func recordAppChange(ctx context.Context, db *bun.DB, before, after models.Apps, userID uuid.UUID) {
	fields := appupdates.ChangedFields(before, after)
	note := strings.TrimSpace(after.ChangeNote)
	if runes := []rune(note); len(runes) > 500 {
		note = string(runes[:500])
	}
	if len(fields) == 0 && note == "" {
		return
	}
	change := models.AppChange{
		AppID:         after.ID,
		UserID:        &userID,
		Fields:        fields,
		VersionBefore: strings.TrimSpace(before.Version),
		VersionAfter:  strings.TrimSpace(after.Version),
		Note:          note,
	}
	if _, err := db.NewInsert().Model(&change).Exec(ctx); err != nil {
		log.WithError(err).WithField("appID", after.ID).Warn("Failed to record what changed in an app")
	}
}
