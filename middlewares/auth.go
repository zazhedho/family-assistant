package middlewares

import (
	"errors"
	"family-assistant/infrastructure/database"
	"family-assistant/internal/authscope"
	permissioncache "family-assistant/internal/cache/permission"
	domainpermission "family-assistant/internal/domain/permission"
	interfaceauth "family-assistant/internal/interfaces/auth"
	interfacepermission "family-assistant/internal/interfaces/permission"
	"family-assistant/pkg/logger"
	"family-assistant/pkg/messages"
	"family-assistant/pkg/response"
	"family-assistant/utils"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
)

type Middleware struct {
	BlacklistRepo   interfaceauth.RepoAuthInterface
	PermissionRepo  interfacepermission.RepoPermissionInterface
	PermissionCache *redis.Client
}

func NewMiddleware(blacklistRepo interfaceauth.RepoAuthInterface, permissionRepo interfacepermission.RepoPermissionInterface) *Middleware {
	return &Middleware{
		BlacklistRepo:   blacklistRepo,
		PermissionRepo:  permissionRepo,
		PermissionCache: database.GetRedisClient(),
	}
}

func (m *Middleware) AuthMiddleware() gin.HandlerFunc {
	return func(ctx *gin.Context) {
		var (
			err       error
			logId     uuid.UUID
			logPrefix string
		)

		logId = utils.GenerateLogId(ctx)
		logPrefix = "[AuthMiddleware]"

		tokenString, dataJWT, err := utils.JwtClaims(ctx)
		if err != nil {
			logger.WriteLogWithContext(ctx, logger.LogLevelError, fmt.Sprintf("%s; Invalid token; Error: %s;", logPrefix, err.Error()))
			res := response.Unauthorized(logId, "Invalid or expired token. Please login again.")
			ctx.AbortWithStatusJSON(http.StatusUnauthorized, res)
			return
		}
		logPrefix += fmt.Sprintf("[%s][%s]", utils.InterfaceString(dataJWT["jti"]), utils.InterfaceString(dataJWT["user_id"]))

		tokenType := strings.TrimSpace(utils.InterfaceString(dataJWT["token_type"]))
		if tokenType != utils.TokenTypeAccess {
			logger.WriteLogWithContext(ctx, logger.LogLevelError, fmt.Sprintf("%s; Invalid token type used on protected route", logPrefix))
			res := response.Unauthorized(logId, "Invalid token type. Please use an access token.")
			ctx.AbortWithStatusJSON(http.StatusUnauthorized, res)
			return
		}

		isBlacklisted, err := m.BlacklistRepo.ExistsByToken(ctx.Request.Context(), tokenString)
		if err != nil {
			logger.WriteLogWithContext(ctx, logger.LogLevelError, fmt.Sprintf("%s; blacklistRepo.ExistsByToken; Error: %+v", logPrefix, err))
			res := response.InternalServerError(logId)
			ctx.AbortWithStatusJSON(http.StatusInternalServerError, res)
			return
		}

		if isBlacklisted {
			logger.WriteLogWithContext(ctx, logger.LogLevelError, fmt.Sprintf("%s; Invalid token; Error: token is blacklisted;", logPrefix))
			res := response.Unauthorized(logId, "Your session is no longer valid. Please login again.")
			ctx.AbortWithStatusJSON(http.StatusUnauthorized, res)
			return
		}

		ctx.Set(utils.CtxKeyAuthData, dataJWT)
		ctx.Set("token", tokenString)
		ctx.Set("userId", utils.InterfaceString(dataJWT["user_id"]))
		ctx.Request = ctx.Request.WithContext(authscope.WithContext(ctx.Request.Context(), authscope.NewFromClaims(dataJWT, nil)))

		ctx.Next()
	}
}

func (m *Middleware) RoleMiddleware(allowedRoles ...string) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		var (
			logId     uuid.UUID
			logPrefix string
		)

		logId = utils.GenerateLogId(ctx)
		logPrefix = "[RoleMiddleware]"

		scope := authscope.FromContext(ctx.Request.Context())
		if strings.TrimSpace(scope.Role) == "" {
			authData, exists := ctx.Get(utils.CtxKeyAuthData)
			if !exists {
				logger.WriteLogWithContext(ctx, logger.LogLevelError, fmt.Sprintf("%s; AuthData not found", logPrefix))
				res := response.Forbidden(logId, messages.AccessDenied)
				ctx.AbortWithStatusJSON(http.StatusForbidden, res)
				return
			}

			dataJWT, ok := authData.(map[string]any)
			if !ok {
				logger.WriteLogWithContext(ctx, logger.LogLevelError, fmt.Sprintf("%s; Invalid AuthData type", logPrefix))
				res := response.Forbidden(logId, messages.AccessDenied)
				ctx.AbortWithStatusJSON(http.StatusForbidden, res)
				return
			}

			scope = authscope.NewFromClaims(dataJWT, nil)
			ctx.Request = ctx.Request.WithContext(authscope.WithContext(ctx.Request.Context(), scope))
		}

		userRole := strings.TrimSpace(scope.Role)
		if userRole == "" {
			logger.WriteLogWithContext(ctx, logger.LogLevelError, fmt.Sprintf("%s; AuthData not found", logPrefix))
			res := response.Forbidden(logId, messages.AccessDenied)
			ctx.AbortWithStatusJSON(http.StatusForbidden, res)
			return
		}

		if userRole == utils.RoleSuperAdmin {
			ctx.Next()
			return
		}

		isAllowed := slices.Contains(allowedRoles, userRole)
		if !isAllowed {
			logger.WriteLogWithContext(ctx, logger.LogLevelError, fmt.Sprintf("%s; User with role '%s' tried to access a restricted route;", logPrefix, userRole))
			res := response.Forbidden(logId, messages.AccessDenied)
			ctx.AbortWithStatusJSON(http.StatusForbidden, res)
			return
		}

		ctx.Next()
	}
}

func (m *Middleware) PermissionMiddleware(resource, action string) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		var (
			logId     uuid.UUID
			logPrefix string
		)

		logId = utils.GenerateLogId(ctx)
		logPrefix = "[PermissionMiddleware]"

		dataJWT, ok := permissionAuthData(ctx, logId, logPrefix)
		if !ok {
			return
		}

		userRole := strings.TrimSpace(utils.InterfaceString(dataJWT["role"]))
		if userRole == "" {
			logger.WriteLogWithContext(ctx, logger.LogLevelError, fmt.Sprintf("%s; there is no role user", logPrefix))
			res := response.Forbidden(logId, messages.AccessDenied)
			ctx.AbortWithStatusJSON(http.StatusForbidden, res)
			return
		}

		// Superadmin bypasses all permission checks
		if userRole == utils.RoleSuperAdmin {
			ctx.Next()
			return
		}

		userId := strings.TrimSpace(utils.InterfaceString(dataJWT["user_id"]))
		if userId == "" {
			logger.WriteLogWithContext(ctx, logger.LogLevelError, fmt.Sprintf("%s; Invalid token claims: user_id is empty", logPrefix))
			res := response.Unauthorized(logId, "Invalid or expired token. Please login again.")
			ctx.AbortWithStatusJSON(http.StatusUnauthorized, res)
			return
		}

		targetResource := strings.TrimSpace(resource)
		targetAction := strings.TrimSpace(action)

		permissionKeys, ok := m.userPermissionKeys(ctx, userId, logId, logPrefix)
		if !ok {
			return
		}

		dataJWT["permissions"] = permissionKeys
		ctx.Set(utils.CtxKeyAuthData, dataJWT)
		ctx.Set("permissions", permissionKeys)

		scope := authscope.NewFromClaims(dataJWT, permissionKeys)
		ctx.Request = ctx.Request.WithContext(authscope.WithContext(ctx.Request.Context(), scope))

		if !scope.Has(targetResource, targetAction) {
			logger.WriteLogWithContext(ctx, logger.LogLevelError, fmt.Sprintf("%s; User '%s' lacks permission '%s:%s'", logPrefix, userId, targetResource, targetAction))
			res := response.Forbidden(logId, messages.AccessDenied)
			ctx.AbortWithStatusJSON(http.StatusForbidden, res)
			return
		}

		ctx.Next()
	}
}

// permissionAuthData returns the JWT claims, aborting with 403 when absent or malformed.
func permissionAuthData(ctx *gin.Context, logId uuid.UUID, logPrefix string) (map[string]any, bool) {
	authData, exists := ctx.Get(utils.CtxKeyAuthData)
	if !exists {
		logger.WriteLogWithContext(ctx, logger.LogLevelError, fmt.Sprintf("%s; AuthData not found", logPrefix))
		ctx.AbortWithStatusJSON(http.StatusForbidden, response.Forbidden(logId, messages.AccessDenied))
		return nil, false
	}
	dataJWT, ok := authData.(map[string]any)
	if !ok {
		logger.WriteLogWithContext(ctx, logger.LogLevelError, fmt.Sprintf("%s; Invalid AuthData type", logPrefix))
		ctx.AbortWithStatusJSON(http.StatusForbidden, response.Forbidden(logId, messages.AccessDenied))
		return nil, false
	}
	return dataJWT, true
}

// userPermissionKeys loads permission keys from cache or repo, aborting on failure.
func (m *Middleware) userPermissionKeys(ctx *gin.Context, userId string, logId uuid.UUID, logPrefix string) ([]string, bool) {
	permissionKeys, cacheHit := permissioncache.GetUserPermissionKeys(ctx.Request.Context(), m.PermissionCache, userId)
	if cacheHit {
		return permissionKeys, true
	}
	permissions, err := m.PermissionRepo.GetUserPermissions(ctx.Request.Context(), userId)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			logger.WriteLogWithContext(ctx, logger.LogLevelWarn, fmt.Sprintf("%s; User '%s' not found when loading permissions", logPrefix, userId))
			ctx.AbortWithStatusJSON(http.StatusForbidden, response.Forbidden(logId, messages.AccessDenied))
			return nil, false
		}
		logger.WriteLogWithContext(ctx, logger.LogLevelError, fmt.Sprintf("%s; Failed to get user permissions: %s", logPrefix, err.Error()))
		ctx.AbortWithStatusJSON(http.StatusInternalServerError, response.InternalServerError(logId))
		return nil, false
	}
	permissionKeys = permissionKeysFromPermissions(permissions)
	permissioncache.SetUserPermissionKeys(ctx.Request.Context(), m.PermissionCache, userId, permissionKeys)
	return permissionKeys, true
}

func permissionKeysFromPermissions(permissions []domainpermission.Permission) []string {
	permissionKeys := make([]string, 0, len(permissions))
	for _, perm := range permissions {
		permissionKey := authscope.PermissionKey(perm.Resource, perm.Action)
		if permissionKey != "" {
			permissionKeys = append(permissionKeys, permissionKey)
		}
	}
	return permissionKeys
}
