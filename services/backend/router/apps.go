package router

import (
	"justapps-backend/handlers/apps"
	"justapps-backend/middlewares"

	"github.com/gin-gonic/gin"
	"github.com/uptrace/bun"
)

func RegisterApps(router *gin.RouterGroup, db *bun.DB) {
	spaces := router.Group("/spaces", middlewares.Auth(db))
	spaces.GET("/management", func(c *gin.Context) { apps.ListAdminSpaces(c, db) })
	spaces.PATCH("/:spaceId/owner", func(c *gin.Context) { apps.TransferSpaceOwner(c, db) })
	spaces.GET("/creation-policy", func(c *gin.Context) { apps.GetSpaceCreationEligibility(c, db) })
	spaces.GET("", func(c *gin.Context) { apps.ListSpaces(c, db) })
	spaces.PATCH("/:spaceId", func(c *gin.Context) { apps.UpdateSpace(c, db) })
	spaces.DELETE("/:spaceId", func(c *gin.Context) { apps.DeleteSpace(c, db) })
	spaces.POST("", func(c *gin.Context) { apps.CreateSpace(c, db) })
	spaces.GET("/:spaceId/group-mappings", func(c *gin.Context) { apps.ListSpaceGroupMappings(c, db) })
	spaces.POST("/:spaceId/group-mappings", func(c *gin.Context) { apps.AddSpaceGroupMapping(c, db) })
	spaces.DELETE("/:spaceId/group-mappings/:mappingId", func(c *gin.Context) { apps.DeleteSpaceGroupMapping(c, db) })
	spaces.GET("/:spaceId/members", func(c *gin.Context) { apps.ListSpaceMembers(c, db) })
	spaces.POST("/:spaceId/invitations", func(c *gin.Context) { apps.InviteSpaceMember(c, db) })
	spaces.POST("/:spaceId/accept", func(c *gin.Context) { apps.AcceptSpaceInvitation(c, db) })
	spaces.DELETE("/:spaceId/members/:userId", func(c *gin.Context) { apps.RemoveSpaceMember(c, db) })
	spaces.GET("/:spaceId/service-accounts", func(c *gin.Context) { apps.ListSpaceServiceAccounts(c, db) })
	spaces.POST("/:spaceId/service-accounts", func(c *gin.Context) { apps.CreateSpaceServiceAccount(c, db) })
	spaces.PATCH("/:spaceId/service-accounts/:accountId", func(c *gin.Context) { apps.UpdateSpaceServiceAccount(c, db) })
	spaces.POST("/:spaceId/service-accounts/:accountId/rotate", func(c *gin.Context) { apps.RotateSpaceServiceAccount(c, db) })
	spaces.DELETE("/:spaceId/service-accounts/:accountId", func(c *gin.Context) { apps.DeleteSpaceServiceAccount(c, db) })
	appsGroup := router.Group("/apps")
	{
		appsGroup.GET("", middlewares.OptionalAuth(db), func(c *gin.Context) {
			apps.GetApps(c, db)
		})
		appsGroup.GET("/health", middlewares.Auth(db), func(c *gin.Context) {
			apps.GetMyHealth(c, db)
		})
		appsGroup.POST("/:id/health/copilot", middlewares.Auth(db), func(c *gin.Context) {
			apps.GenerateHealthCopilot(c, db)
		})
		appsGroup.POST("/creation/suggest", middlewares.Auth(db), func(c *gin.Context) {
			apps.SuggestAppCreation(c, db)
		})
		appsGroup.POST("/changelog/suggest", middlewares.Auth(db), func(c *gin.Context) {
			apps.SuggestChangelog(c, db)
		})
		appsGroup.GET("/:id", middlewares.OptionalAuth(db), func(c *gin.Context) {
			apps.GetApp(c, db)
		})
		appsGroup.GET("/:id/gitlab", middlewares.OptionalAuth(db), func(c *gin.Context) {
			apps.GetGitLabIntegration(c, db)
		})
		appsGroup.GET("/:id/repository", middlewares.OptionalAuth(db), func(c *gin.Context) {
			apps.GetGitLabIntegration(c, db)
		})
		appsGroup.GET("/:id/ratings", middlewares.OptionalAuth(db), func(c *gin.Context) {
			apps.GetRatings(c, db)
		})
		appsGroup.GET("/:id/faq", middlewares.OptionalAuth(db), func(c *gin.Context) {
			apps.GetFAQ(c, db)
		})
		appsGroup.GET("/:id/faq/questions/:questionId/answers", middlewares.OptionalAuth(db), func(c *gin.Context) {
			apps.GetFAQAnswers(c, db)
		})
		appsGroup.GET("/:id/releases", middlewares.OptionalAuth(db), func(c *gin.Context) {
			apps.ListReleases(c, db)
		})

		// Rating modifications require Auth
		ratingAuthGroup := appsGroup.Group("/:id/ratings")
		ratingAuthGroup.Use(middlewares.Auth(db))
		{
			ratingAuthGroup.POST("", func(c *gin.Context) {
				apps.AddRating(c, db)
			})
			ratingAuthGroup.DELETE("/:ratingId", func(c *gin.Context) {
				apps.DeleteRating(c, db)
			})
		}

		// FAQ reads follow app-store visibility; questions, answers, votes, and
		// moderation actions require an authenticated user.
		faqQuestionGroup := appsGroup.Group("/:id/faq/questions")
		faqQuestionGroup.Use(middlewares.Auth(db))
		{
			faqQuestionGroup.POST("", func(c *gin.Context) {
				apps.CreateFAQQuestion(c, db)
			})
			faqQuestionGroup.DELETE("/:questionId", func(c *gin.Context) {
				apps.DeleteFAQQuestion(c, db)
			})
			faqQuestionGroup.POST("/:questionId/answers", func(c *gin.Context) {
				apps.CreateFAQAnswer(c, db)
			})
			faqQuestionGroup.DELETE("/:questionId/answers/:answerId", func(c *gin.Context) {
				apps.DeleteFAQAnswer(c, db)
			})
		}

		faqAnswerGroup := appsGroup.Group("/:id/faq/answers/:answerId")
		faqAnswerGroup.Use(middlewares.Auth(db))
		faqAnswerGroup.PATCH("/acceptance", func(c *gin.Context) { apps.SetFAQAnswerAcceptance(c, db, false) })
		{
			faqAnswerGroup.POST("/upvote", func(c *gin.Context) {
				apps.UpvoteFAQAnswer(c, db)
			})
			faqAnswerGroup.DELETE("/upvote", func(c *gin.Context) {
				apps.RemoveFAQAnswerUpvote(c, db)
			})
			faqAnswerGroup.PATCH("", func(c *gin.Context) {
				apps.UpdateFAQAnswerHighlights(c, db)
			})
		}

		// Create, Update, Delete -> available for standard users with ownership checks inside handlers.
		userGroup := appsGroup.Group("")
		userGroup.Use(middlewares.Auth(db))
		{
			userGroup.POST("/:id/publish", func(c *gin.Context) { apps.PublishSpaceApp(c, db) })
			userGroup.POST("/:id/move", func(c *gin.Context) { apps.MoveApp(c, db) })
			userGroup.POST("", func(c *gin.Context) {
				apps.CreateApp(c, db)
			})
			userGroup.PUT("/:id", func(c *gin.Context) {
				apps.UpdateApp(c, db)
			})
			userGroup.PATCH("/:id/visibility", func(c *gin.Context) {
				apps.SetAppVisibility(c, db)
			})
			userGroup.DELETE("/:id", func(c *gin.Context) {
				apps.DeleteApp(c, db)
			})
			userGroup.GET("/:id/editors", func(c *gin.Context) {
				apps.ListAppEditors(c, db)
			})
			userGroup.PUT("/:id/editors", func(c *gin.Context) {
				apps.ReplaceAppEditors(c, db)
			})
		}

		gitlabGroup := appsGroup.Group("/:id/gitlab")
		gitlabGroup.Use(middlewares.Auth(db))
		{
			gitlabGroup.PUT("", func(c *gin.Context) {
				apps.UpsertGitLabIntegration(c, db)
			})
			gitlabGroup.POST("/sync", func(c *gin.Context) {
				apps.SyncGitLabIntegration(c, db)
			})
			gitlabGroup.POST("/approve", func(c *gin.Context) {
				apps.ApproveGitLabIntegration(c, db)
			})
			gitlabGroup.DELETE("", func(c *gin.Context) {
				apps.DeleteGitLabIntegration(c, db)
			})
		}

		repositoryGroup := appsGroup.Group("/:id/repository")
		repositoryGroup.Use(middlewares.Auth(db))
		{
			repositoryGroup.PUT("", func(c *gin.Context) {
				apps.UpsertGitLabIntegration(c, db)
			})
			repositoryGroup.POST("/sync", func(c *gin.Context) {
				apps.SyncGitLabIntegration(c, db)
			})
			repositoryGroup.POST("/approve", func(c *gin.Context) {
				apps.ApproveGitLabIntegration(c, db)
			})
			repositoryGroup.DELETE("", func(c *gin.Context) {
				apps.DeleteGitLabIntegration(c, db)
			})
		}

		// Transfer ownership — admin only
		transferGroup := appsGroup.Group("/:id/transfer")
		transferGroup.Use(middlewares.Admin(db))
		{
			transferGroup.PUT("", func(c *gin.Context) {
				apps.TransferApp(c, db)
			})
		}

		// Favorites — requires auth
		favGroup := appsGroup.Group("/:id/favorite")
		favGroup.Use(middlewares.Auth(db))
		{
			favGroup.POST("", func(c *gin.Context) {
				apps.AddFavorite(c, db)
			})
			favGroup.DELETE("", func(c *gin.Context) {
				apps.RemoveFavorite(c, db)
			})
		}

		// Related-app reads follow app-store visibility; writes require auth.
		appsGroup.GET("/:id/related", middlewares.OptionalAuth(db), func(c *gin.Context) {
			apps.GetRelatedApps(c, db)
		})
		relatedAuthGroup := appsGroup.Group("/:id/related")
		relatedAuthGroup.Use(middlewares.Auth(db))
		{
			relatedAuthGroup.POST("", func(c *gin.Context) {
				apps.AddRelatedApp(c, db)
			})
			relatedAuthGroup.DELETE("/:relatedId", func(c *gin.Context) {
				apps.RemoveRelatedApp(c, db)
			})
		}
	}

	// App-group reads follow app-store visibility. App submitters can create
	// groups and add their own apps; admins retain full group management.
	groupsGroup := router.Group("/app-groups")
	{
		groupsGroup.GET("", middlewares.OptionalAuth(db), func(c *gin.Context) {
			apps.ListGroups(c, db)
		})
		groupsGroup.GET("/:groupId/members", middlewares.OptionalAuth(db), func(c *gin.Context) {
			apps.GetGroupMembers(c, db)
		})

		groupsSubmitterGroup := groupsGroup.Group("")
		groupsSubmitterGroup.Use(middlewares.Auth(db))
		{
			groupsSubmitterGroup.POST("", func(c *gin.Context) {
				apps.CreateGroup(c, db)
			})
			groupsSubmitterGroup.POST("/:groupId/members", func(c *gin.Context) {
				apps.AddGroupMember(c, db)
			})
			groupsSubmitterGroup.DELETE("/:groupId/members/:appId", func(c *gin.Context) {
				apps.RemoveGroupMember(c, db)
			})
		}

		groupsAdminGroup := groupsGroup.Group("")
		groupsAdminGroup.Use(middlewares.Admin(db))
		{
			groupsAdminGroup.PUT("/:groupId", func(c *gin.Context) {
				apps.UpdateGroup(c, db)
			})
			groupsAdminGroup.DELETE("/:groupId", func(c *gin.Context) {
				apps.DeleteGroup(c, db)
			})
		}
	}
}
