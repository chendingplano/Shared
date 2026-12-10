// //////////////////////////////////////////////////////////////
// EchoFactory provides the Echo implementation of RequestContext.
// This package exists to break the import cycle between
// RequestHandlers and auth-middleware.
//
// Created: 2026/01/14 by Chen Ding
// //////////////////////////////////////////////////////////////

package EchoFactory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/chendingplano/shared/go/api/ApiTypes"
	"github.com/chendingplano/shared/go/api/ApiUtils"
	"github.com/chendingplano/shared/go/api/loggerutil"
	"github.com/chendingplano/shared/go/api/sysdatastores"
	"github.com/labstack/echo/v4"
	"golang.org/x/crypto/bcrypt"
)

// AuthenticatorFunc is a function type for authentication.
// This allows dependency injection to avoid import cycles.
type AuthenticatorFunc func(rc ApiTypes.RequestContext) (*ApiTypes.UserInfo, error)

// DefaultAuthenticator is set by auth-middleware package during init
// (shared/go/api/authmiddleware/auth.go)
// This breaks the import cycle by using runtime registration instead of compile-time imports.
var DefaultAuthenticator AuthenticatorFunc

// GetUserInfoByUserIDFunc should be set by kratos.go to break compile-time circular imports!!!
type GetUserInfoByUserIDFuncDef func(logger ApiTypes.JimoLogger, user_id string) (*ApiTypes.UserInfo, error)

var GetUserInfoByUserIDFunc GetUserInfoByUserIDFuncDef

// GetUserInfoByEmailFunc should be set by kratos.go to break compile-time circular imports!!!
type GetUserInfoByEmailFuncDef func(logger ApiTypes.JimoLogger, email string) (*ApiTypes.UserInfo, error)

var GetUserInfoByEmailFunc GetUserInfoByEmailFuncDef

// KratosMarkUserVerifiedFunc should be set by kratos.go to break compile-time circular imports!!!
// This function marks a user as verified by setting their identity state to "active"
type KratosMarkUserVerifiedFuncDef func(logger ApiTypes.JimoLogger, email string) error

var KratosMarkUserVerifiedFunc KratosMarkUserVerifiedFuncDef

// KratosUpdatePasswordFunc should be set by kratos.go to break compile-time circular imports!!!
// This function updates a user's password in Kratos
type KratosUpdatePasswordFuncDef func(logger ApiTypes.JimoLogger, email string, plaintextPassword string) error

var KratosUpdatePasswordFunc KratosUpdatePasswordFuncDef

// KratosUpdateIdentityFunc should be set by kratos.go to break compile-time circular imports!!!
// This function updates a Kratos identity's traits, metadata_public, and state
type KratosUpdateIdentityFuncDef func(
	logger ApiTypes.JimoLogger,
	identityID string,
	traits map[string]interface{},
	metadataPublic map[string]interface{},
	state *string) error

var KratosUpdateIdentityFunc KratosUpdateIdentityFuncDef

// UpdateAppTokenByEmailFuncDef
type UpdateAppTokenByEmailFuncDef func(
	logger ApiTypes.JimoLogger,
	email string,
	tokenName string,
	token string) error

var UpdateAppTokenByEmailFunc UpdateAppTokenByEmailFuncDef

type GetUserInfoByAppTokenFuncDef func(
	logger ApiTypes.JimoLogger,
	token_name string,
	token string) ([]*ApiTypes.UserInfo, error)

var GetUserInfoByAppTokenFunc GetUserInfoByAppTokenFuncDef

type echoContext struct {
	c            echo.Context
	ctx          context.Context
	logger       ApiTypes.JimoLogger
	call_flow    []string
	user_info    *ApiTypes.UserInfo
	user_checked bool
	is_admin     bool
}

func NewRCAsAdmin(loc string) ApiTypes.RequestContext {
	// This RC is used internally!
	ctx := context.Background()
	logger := loggerutil.CreateDefaultLogger("MID-20261210-24")
	ee := &echoContext{
		call_flow:    []string{loc},
		ctx:          ctx,
		logger:       logger,
		user_checked: false,
		is_admin:     true,
	}

	ee.PushCallFlow(loc)
	return ee
}

func NewFromEcho(c echo.Context, loc string) ApiTypes.RequestContext {
	ctx := c.Request().Context()
	logger := loggerutil.CreateLoggerFromContext(ctx, "MID-20261111-01")
	ee := &echoContext{
		c:         c,
		call_flow: []string{loc},
		ctx:       ctx,
		logger:    logger,
		is_admin:  false,
	}

	ee.PushCallFlow(loc)
	return ee
}

func (e *echoContext) Context() context.Context {
	return e.c.Request().Context()
}

func (e *echoContext) GetRequest() *http.Request {
	return e.c.Request()
}

func (e *echoContext) GetBody() io.ReadCloser {
	return e.c.Request().Body
}

func (e *echoContext) Close() {
	e.logger.Close()
}

func (e *echoContext) FormValue(name string) string {
	return e.c.FormValue(name)
}

func (e *echoContext) GetUserID() string {
	if e.user_info != nil {
		return e.user_info.UserId
	}

	if e.user_checked {
		return ""
	}

	e.user_info = e.IsAuthenticated()
	e.user_checked = true
	if e.user_info != nil {
		return e.user_info.UserId
	}
	return ""
}

func (e *echoContext) GetCookie(name string) string {
	cookie, err := e.c.Cookie(name)
	if err == nil {
		return cookie.Value
	}
	return ""
}

func (e *echoContext) QueryParam(key string) string {
	return e.c.QueryParam(key)
}

// func (e *echoContext) SetCookie(cookie *http.Cookie) {
func (e *echoContext) SetCookie(session_id string) {
	is_secure := ApiUtils.IsSecure()
	cookie := new(http.Cookie)
	cookie.Name = "session_id"
	cookie.Value = session_id
	cookie.Path = "/"
	cookie.HttpOnly = true
	cookie.Secure = is_secure
	cookie.SameSite = http.SameSiteStrictMode
	cookie.MaxAge = 72 * 60 * 60 // 72 hours in seconds
	e.c.SetCookie(cookie)
}

// DeleteCookie clears a cookie by setting MaxAge to -1, which tells the browser to delete it.
func (e *echoContext) DeleteCookie(name string) {
	is_secure := ApiUtils.IsSecure()
	cookie := &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     "/",
		MaxAge:   -1, // Tells browser to delete the cookie
		HttpOnly: true,
		Secure:   is_secure,
		SameSite: http.SameSiteStrictMode,
	}
	e.c.SetCookie(cookie)
}

func (e *echoContext) ReqID() string {
	if id, ok := e.c.Get(string(ApiTypes.RequestIDKey)).(string); ok && id != "" {
		return id
	}
	// Generate and store
	id := ApiUtils.GenerateRequestID("e")
	e.c.Set(string(ApiTypes.RequestIDKey), id)
	return id
}

func (e *echoContext) SetReqID(reqID string) {
	e.c.Set(string(ApiTypes.RequestIDKey), reqID)
}

func (e *echoContext) GetLogger() ApiTypes.JimoLogger {
	return e.logger
}

func (e *echoContext) Bind(v interface{}) error {
	return e.c.Bind(v)
}

func (e *echoContext) GenerateAuthToken(email string) (string, error) {
	// For Echo/PostgreSQL/MySQL, we don't use Pocketbase auth tokens
	// Instead, we return a session-based token or JWT
	// This is a placeholder - implement based on your auth strategy
	token := ApiUtils.GenerateSecureToken(32)
	return token, nil
}

func (e *echoContext) UpdatePassword(
	email string,
	plaintextPassword string) (bool, int, string) {

	var err error
	if os.Getenv("AUTH_USE_KRATOS") == "true" {
		err = KratosUpdatePasswordFunc(e.logger, email, plaintextPassword)
		if err != nil {
			error_msg := fmt.Sprintf("failed to update password in Kratos, email:%s, err:%v", email, err)
			e.logger.Error("failed to update password in Kratos (MID-20261210-23)", "email", email, "error", err)

			sysdatastores.AddActivityLog(ApiTypes.ActivityLogDef{
				ActivityName: ApiTypes.ActivityName_Auth,
				ActivityType: ApiTypes.ActivityType_PasswordUpdateFailure,
				AppName:      ApiTypes.AppName_Auth,
				ModuleName:   ApiTypes.ModuleName_EmailAuth,
				ActivityMsg:  &error_msg,
				CallerLoc:    "SHD_EFC_248"})

			return false, http.StatusInternalServerError, error_msg
		}
		return true, 0, ""
	}

	// Hash password
	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(plaintextPassword), bcrypt.DefaultCost)
	if err != nil {
		error_msg := fmt.Sprintf("failed to hash password, email:%s, err:%v", email, err)
		e.logger.Error("failed to hash password (MID-20261210-55)", "email", email, "error", err)

		sysdatastores.AddActivityLog(ApiTypes.ActivityLogDef{
			ActivityName: ApiTypes.ActivityName_Auth,
			ActivityType: ApiTypes.ActivityType_PasswordUpdateFailure,
			AppName:      ApiTypes.AppName_Auth,
			ModuleName:   ApiTypes.ModuleName_EmailAuth,
			ActivityMsg:  &error_msg,
			CallerLoc:    "SHD_RCP_218"})

		return false, http.StatusInternalServerError, error_msg
	}

	err = sysdatastores.UpdatePasswordByEmail(e, email, string(hashedPassword))
	if err != nil {
		error_msg := fmt.Sprintf("failed to update password in database, email:%s, err:%v", email, err)
		e.logger.Error("failed to update password (MID-20261210-25)", "email", email, "error", err)

		sysdatastores.AddActivityLog(ApiTypes.ActivityLogDef{
			ActivityName: ApiTypes.ActivityName_Auth,
			ActivityType: ApiTypes.ActivityType_PasswordUpdateFailure,
			AppName:      ApiTypes.AppName_Auth,
			ModuleName:   ApiTypes.ModuleName_EmailAuth,
			ActivityMsg:  &error_msg,
			CallerLoc:    "SHD_RCP_238"})

		return false, http.StatusInternalServerError, error_msg
	}

	return true, 0, ""
}

func (e *echoContext) VerifyUserPassword(
	userInfo *ApiTypes.UserInfo,
	password string) (bool, int, string) {

	logger := e.logger

	// With Kratos, password verification is handled through login flows,
	// not direct bcrypt comparison. Use HandleEmailLoginKratos instead.
	if os.Getenv("AUTH_USE_KRATOS") == "true" {
		error_msg := "Direct password verification not supported with Kratos - use login flow (HandleEmailLoginKratos) (SHD_EFC_233)"
		logger.Error("VerifyUserPassword called with Kratos enabled (MID-20261210-26)",
			"email", func() string {
				if userInfo != nil {
					return userInfo.Email
				}
				return "nil"
			}())

		sysdatastores.AddActivityLog(ApiTypes.ActivityLogDef{
			ActivityName: ApiTypes.ActivityName_Auth,
			ActivityType: ApiTypes.ActivityType_InvalidPassword,
			AppName:      ApiTypes.AppName_Auth,
			ModuleName:   ApiTypes.ModuleName_EmailAuth,
			ActivityMsg:  &error_msg,
			CallerLoc:    "SHD_EFC_233"})

		return false, http.StatusBadRequest, error_msg
	}

	if userInfo == nil {
		logger.Warn("userInfo is nil (MID-20261210-27)")
		return false, http.StatusNotFound, "userInfo is nil (SHD_RCE_131)"
	}

	if userInfo.Password == "" {
		logger.Info("login attempt for account without password set",
			"email", userInfo.Email)

		// Do not auto-send password reset emails here. Instead, return a clear
		// message so the frontend can tell the user to sign in with Google or
		// use "Forgot Password" to create a password.
		msg := "Your account was created with Google sign-in and does not have a password. " +
			"Please use the \"Login with Google\" button, or click \"Forgot Password\" to set one."
		return false, ApiTypes.CustomHttpStatus_PasswordNotSet, msg
	}

	// Hash password
	err := bcrypt.CompareHashAndPassword([]byte(userInfo.Password), []byte(password))
	if err != nil {
		error_msg := fmt.Sprintf("invalid password, email:%s", userInfo.Email)
		logger.Warn("password mismatch (MID-20261210-28)", "error", err, "email", userInfo.Email)

		sysdatastores.AddActivityLog(ApiTypes.ActivityLogDef{
			ActivityName: ApiTypes.ActivityName_Auth,
			ActivityType: ApiTypes.ActivityType_InvalidPassword,
			AppName:      ApiTypes.AppName_Auth,
			ModuleName:   ApiTypes.ModuleName_EmailAuth,
			ActivityMsg:  &error_msg,
			CallerLoc:    "SHD_EML_248"})

		return false, http.StatusUnauthorized, error_msg
	}

	logger.Info("verify user password success", "email", userInfo.Email)
	return true, 0, ""
}

func (e *echoContext) GetUserInfoByToken(token string) (*ApiTypes.UserInfo, bool) {
	if e.user_info != nil {
		return e.user_info, true
	}

	// Note: Verification tokens (VToken) are managed by Kratos flows when AUTH_USE_KRATOS=true.
	// This function is only used in non-Kratos flows (e.g., portal invites with old auth).
	// If needed with Kratos, tokens should be stored in identity metadata_public.
	if os.Getenv("AUTH_USE_KRATOS") == "true" {
		e.logger.Error("GetUserInfoByToken called with Kratos enabled - Tokens managed by Kratos flows (MID-20261210-29)",
			"token", ApiUtils.MaskToken(token))
		return nil, false
	}

	user_info, err := sysdatastores.GetUserInfoByToken(e, token)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// No user found with that email
			e.logger.Error("No user found (MID-20261210-30)", "token", ApiUtils.MaskToken(token))
			return user_info, false
		}

		// Real database error
		e.logger.Error("failed to get user by token (MID-20261210-31)", "error", err, "token", ApiUtils.MaskToken(token))
		return nil, false
	}

	e.user_info = user_info
	return user_info, true
}

func (e *echoContext) GetUserInfoByAppToken(token_name string, token string) (*ApiTypes.UserInfo, bool) {
	if e.user_info != nil {
		return e.user_info, true
	}

	if os.Getenv("AUTH_USE_KRATOS") != "true" {
		e.logger.Error("GetUserInfoByAppToken is accessible with Kratos only, token_name:%s, token:%s (MID-20261210-32)",
			token_name, ApiUtils.MaskToken(token))
		return nil, false
	}

	user_infos, err := GetUserInfoByAppTokenFunc(e.logger, token_name, token)
	if err != nil {
		e.logger.Error("failed retrieving user info by token (MID-20261210-33)", "error", err,
			"token_name", token_name, "token", ApiUtils.MaskToken(token))
		return nil, false
	}

	if len(user_infos) == 0 {
		e.logger.Warn("User not found (MID-20261210-34)", "token_name", token_name, "token", ApiUtils.MaskToken(token))
		return nil, false
	}

	if len(user_infos) > 1 {
		e.logger.Warn("Token matches multiple users (MID-20261210-35)", "token_name", token_name, "token", ApiUtils.MaskToken(token))
	}
	return user_infos[0], true
}

func (e *echoContext) GetUserInfoByEmail(email string) (*ApiTypes.UserInfo, bool) {
	// The cached user is the signed-in one: reuse it only when it is the person asked for,
	// or an admin looking up someone else gets their own record back.
	if e.user_info != nil && strings.EqualFold(e.user_info.Email, email) {
		return e.user_info, true
	}

	var user_info *ApiTypes.UserInfo
	var err error
	if os.Getenv("AUTH_USE_KRATOS") == "true" {
		user_info, err = GetUserInfoByEmailFunc(e.logger, email)
	} else {
		user_info, err = sysdatastores.GetUserInfoByEmail(e, email)
	}

	if err != nil {
		// Possible reasons:
		// 1. user not found: user not found
		// 2. user pending verify:
		// 3. database error: error: xxx
		// 4. invalid user: (status not active)
		if errors.Is(err, sql.ErrNoRows) {
			// No user found with that email
			e.logger.Warn("No user found (MID-20261210-36)", "email", email)
			return nil, false
		}

		errorMsg := err.Error()
		if strings.HasPrefix(errorMsg, "(SHD_0216105000)") {
			// No user found with that email
			e.logger.Warn("No user found (MID-20261210-37)", "email", email)
			return nil, false
		}

		// Real database error
		e.logger.Error("failed get user by email (MID-20261210-38)", "error", err, "email", email)
		return nil, false
	}

	if user_info == nil {
		e.logger.Warn("No user found (MID-20261210-39)", "email", email)
		return nil, false
	}

	// Login flows rely on the first lookup becoming the request's user; never replace a signed-in one.
	if e.user_info == nil {
		e.user_info = user_info
	}
	return user_info, true
}

func (e *echoContext) GetUserInfoByUserID(user_id string) (*ApiTypes.UserInfo, bool) {
	// Same as GetUserInfoByEmail: the cached signed-in user only answers for their own ID.
	if e.user_info != nil && e.user_info.UserId == user_id {
		return e.user_info, true
	}

	var user_info *ApiTypes.UserInfo
	var err error
	if os.Getenv("AUTH_USE_KRATOS") == "true" {
		user_info, err = GetUserInfoByUserIDFunc(e.logger, user_id)
	} else {
		user_info, err = sysdatastores.GetUserInfoByUserID(e, user_id)
	}

	if err != nil {
		// Possible reasons:
		// 1. user not found: user not found
		// 2. user pending verify:
		// 3. database error: error: xxx
		// 4. invalid user: (status not active)
		if errors.Is(err, sql.ErrNoRows) || strings.Contains(err.Error(), "identity not found") {
			// No user found (DB or Kratos)
			e.logger.Warn("No user found (MID-20261210-40)", "user_id", user_id)
			return nil, false
		}

		// Real database error
		e.logger.Error("failed get user by user id (MID-20261210-41)", "user_id", user_id, "error", err)
		return nil, false
	}

	return user_info, true
}

func (e *echoContext) SaveSession(
	login_method string,
	session_id string,
	auth_token string,
	user_name string,
	user_name_type string,
	user_reg_id string,
	user_email string,
	expiry time.Time,
	need_update_user bool) error {

	// With Kratos, sessions are managed by Kratos, not our database.
	// Kratos maintains its own session store and provides session management APIs.
	if os.Getenv("AUTH_USE_KRATOS") == "true" {
		e.logger.Warn("SaveSession called with Kratos enabled - sessions managed by Kratos, skipping (MID-20261210-42)",
			"login_method", login_method,
			"user_email", user_email)
		return nil
	}

	return sysdatastores.SaveSession(e, login_method, session_id, auth_token,
		user_name, user_name_type, user_reg_id,
		user_email, expiry, need_update_user)
}

func (e *echoContext) MarkUserVerified(email string) error {
	// With Kratos, email verification is managed by Kratos flows.
	// However, for admin override or manual verification, we can update the identity state.
	if os.Getenv("AUTH_USE_KRATOS") == "true" {
		return KratosMarkUserVerifiedFunc(e.logger, email)
	}

	return sysdatastores.MarkUserVerified(e, email)
}

func (e *echoContext) UpdateTokenByEmail(email string, token string) error {
	// With Kratos, verification tokens are managed by Kratos flows, not stored in our database.
	// Email verification is handled through Kratos verification flows.
	if os.Getenv("AUTH_USE_KRATOS") == "true" {
		e.logger.Warn("UpdateTokenByEmail called with Kratos enabled - tokens managed by Kratos flows (MID-20261210-43)",
			"email", email)
		// Verification tokens are managed by Kratos, not stored in our database
		// Return error to indicate this operation is not supported with Kratos
		return fmt.Errorf("[SHD_0214081800] UpdateTokenByEmail not supported with Kratos - use Kratos verification flows")
	}

	return fmt.Errorf("[MID_26030301] table 'users' not supported")
}

func (e *echoContext) UpdateAppTokenByEmail(email string, token_name string, token string) error {
	if os.Getenv("AUTH_USE_KRATOS") != "true" {
		return fmt.Errorf("[SHD_0214081801] UpdateAppTokenByEmail is supported with Kratos only!")
	}

	err := UpdateAppTokenByEmailFunc(e.logger, email, token_name, token)
	if err == nil {
		e.logger.Info("App token updated", "token_name", token_name, "token", ApiUtils.MaskToken(token))
		return nil
	}

	return fmt.Errorf("[SHD_0214094100] failed updating app token, token_name:%s, token:%s", token_name, token)
}

func (e *echoContext) UpsertUser(
	user_info *ApiTypes.UserInfo,
	plain_password string,
	verified bool,
	admin bool,
	is_owner bool,
	email_visibility bool,
	need_read bool) (*ApiTypes.UserInfo, error) {

	logger := e.logger
	logger.Trace("upsert user (MID-20261210-44)")

	// With Kratos, user management is different:
	// - User creation: handled by signup flows (HandleEmailSignupKratos)
	// - User updates: use KratosUpdateIdentity to update traits and metadata_public
	// - Passwords: cannot be directly set (must use recovery/settings flows)
	if os.Getenv("AUTH_USE_KRATOS") == "true" {
		logger.Info("UpsertUser called with Kratos - delegating to Kratos identity management",
			"email", user_info.Email)

		if plain_password != "" {
			logger.Warn("Password cannot be set directly with Kratos - use recovery/settings flows (MID-20261210-45)",
				"email", user_info.Email)
			// Continue without setting password
		}

		// Check if user exists
		var user_info_found *ApiTypes.UserInfo
		var found bool
		if need_read {
			user_info_found, found = e.GetUserInfoByEmail(user_info.Email)
			if !found {
				// User doesn't exist - creation should go through signup flows
				logger.Error("User not found - creation should use signup flows (MID-20261210-46)", "email", user_info.Email)
				return nil, fmt.Errorf("user creation with Kratos should use signup flows (SHD_EFC_479)")
			}
		} else {
			// Without need_read, we assume user exists and we're updating
			user_info_found, found = e.GetUserInfoByEmail(user_info.Email)
			if !found {
				logger.Error("User not found for update (MID-20261210-47)", "email", user_info.Email)
				return nil, fmt.Errorf("user not found for update (SHD_EFC_480)")
			}
		}

		// Build Kratos update
		traits := make(map[string]interface{})
		metadataPublic := make(map[string]interface{})
		var state *string
		isDirty := false

		// Update traits (email, firstName, lastName)
		if user_info.Email != "" && user_info.Email != user_info_found.Email {
			traits["email"] = user_info.Email
			isDirty = true
		}
		if user_info.FirstName != "" && user_info.FirstName != user_info_found.FirstName {
			if traits["name"] == nil {
				traits["name"] = make(map[string]interface{})
			}
			traits["name"].(map[string]interface{})["first"] = user_info.FirstName
			isDirty = true
		}
		if user_info.LastName != "" && user_info.LastName != user_info_found.LastName {
			if traits["name"] == nil {
				traits["name"] = make(map[string]interface{})
			}
			traits["name"].(map[string]interface{})["last"] = user_info.LastName
			isDirty = true
		}

		// Update metadata_public (admin, is_owner, avatar, etc.)
		resolvedRoles := resolveUpdatedRoles(user_info_found.Roles, user_info.Roles, admin)
		if !rolesEqual(resolvedRoles, user_info_found.Roles) {
			metadataPublic["roles"] = resolvedRoles
			isDirty = true
		}
		if admin != user_info_found.Admin || !rolesEqual(resolvedRoles, user_info_found.Roles) {
			metadataPublic["admin"] = admin
			isDirty = true
		}
		if is_owner != user_info_found.IsOwner {
			metadataPublic["is_owner"] = is_owner
			isDirty = true
		}
		if user_info.Avatar != "" && user_info.Avatar != user_info_found.Avatar {
			metadataPublic["avatar"] = user_info.Avatar
			isDirty = true
		}

		// Update state based on verified flag and user_status
		if user_info.UserStatus != "" && user_info.UserStatus != user_info_found.UserStatus {
			state = &user_info.UserStatus
			isDirty = true
		} else if verified != user_info_found.Verified {
			newState := "active"
			if !verified {
				newState = "inactive"
			}
			state = &newState
			isDirty = true
		}

		if !isDirty {
			logger.Info("No changes for user", "email", user_info.Email)
			user_info_found.Roles = resolvedRoles
			e.user_info = user_info_found
			return e.user_info, nil
		}

		// Perform update via Kratos
		if KratosUpdateIdentityFunc == nil {
			logger.Error("KratosUpdateIdentityFunc not initialized (MID-20261210-48)")
			return nil, fmt.Errorf("Kratos functions not initialized (SHD_EFC_481)")
		}

		err := KratosUpdateIdentityFunc(logger, user_info_found.UserId, traits, metadataPublic, state)
		if err != nil {
			logger.Error("Failed to update user in Kratos (MID-20261210-49)", "email", user_info.Email, "error", err)
			return nil, fmt.Errorf("failed to update user in Kratos (SHD_EFC_481): %w", err)
		}

		// Re-fetch updated user info
		updated_user, found := e.GetUserInfoByEmail(user_info.Email)
		if !found {
			logger.Error("Failed to fetch updated user (MID-20261210-50)", "email", user_info.Email)
			return nil, fmt.Errorf("failed to fetch updated user (SHD_EFC_482)")
		}

		e.user_info = updated_user
		logger.Info("Updated user in Kratos", "email", user_info.Email, "identity_id", updated_user.UserId)
		return e.user_info, nil
	}

	// Original implementation for non-Kratos mode
	var is_dirty bool = false
	if need_read {
		// Check if user exists
		user_info_found, found := e.GetUserInfoByEmail(user_info.Email)
		if !found {
			logger.Error("user not found (MID-20261210-51)", "email", user_info.Email)
			if plain_password != "" {
				hashedPwd, _ := bcrypt.GenerateFromPassword([]byte(plain_password), bcrypt.DefaultCost)
				user_info.Password = string(hashedPwd)
				is_dirty = true
			}
		} else {
			// Update existing user info
			if user_info.UserName == "" {
				user_info.UserName = user_info_found.UserName
			} else if user_info.UserName != user_info_found.UserName {
				is_dirty = true
			}

			// Immutable once set
			if user_info.UserIdType == "" {
				user_info.UserIdType = user_info_found.UserIdType
			}

			if user_info.FirstName == "" {
				user_info.FirstName = user_info_found.FirstName
			} else if user_info.FirstName != user_info_found.FirstName {
				is_dirty = true
			}

			if user_info.LastName == "" {
				user_info.LastName = user_info_found.LastName
			} else if user_info.LastName != user_info_found.LastName {
				is_dirty = true
			}

			if user_info.Email == "" {
				user_info.Email = user_info_found.Email
			} else if user_info.Email != user_info_found.Email {
				is_dirty = true
			}

			// Immutable once set
			if user_info.AuthType == "" {
				user_info.AuthType = user_info_found.AuthType
			}

			if user_info.UserStatus == "" {
				user_info.UserStatus = user_info_found.UserStatus
			} else if user_info.UserStatus != user_info_found.UserStatus {
				is_dirty = true
			}

			if plain_password != "" {
				hashedPwd, _ := bcrypt.GenerateFromPassword([]byte(plain_password), bcrypt.DefaultCost)
				user_info.Password = string(hashedPwd)
				is_dirty = true
			}

			if user_info.VToken == "" {
				user_info.VToken = user_info_found.VToken
			} else if user_info.VToken != user_info_found.VToken {
				is_dirty = true
			}

			if user_info.Avatar == "" {
				user_info.Avatar = user_info_found.Avatar
			} else if user_info.Avatar != user_info_found.Avatar {
				is_dirty = true
			}

			if user_info.UserMobile == "" {
				user_info.UserMobile = user_info_found.UserMobile
			} else if user_info.UserMobile != user_info_found.UserMobile {
				is_dirty = true
			}

			if user_info.UserAddress == "" {
				user_info.UserAddress = user_info_found.UserAddress
			} else if user_info.UserAddress != user_info_found.UserAddress {
				is_dirty = true
			}

			if user_info.Locale == "" {
				user_info.Locale = user_info_found.Locale
			} else if user_info.Locale != user_info_found.Locale {
				is_dirty = true
			}

			if user_info.OutlookAccessToken == "" {
				user_info.OutlookAccessToken = user_info_found.OutlookAccessToken
			} else if user_info.OutlookAccessToken != user_info_found.OutlookAccessToken {
				is_dirty = true
			}

			if user_info.OutlookRefreshToken == "" {
				user_info.OutlookRefreshToken = user_info_found.OutlookRefreshToken
			} else if user_info.OutlookRefreshToken != user_info_found.OutlookRefreshToken {
				is_dirty = true
			}

			if user_info.OutlookTokenExpiresAt.IsZero() {
				user_info.OutlookTokenExpiresAt = user_info_found.OutlookTokenExpiresAt
			} else if user_info.OutlookTokenExpiresAt != user_info_found.OutlookTokenExpiresAt {
				is_dirty = true
			}

			if user_info.OutlookSubExpiresAt.IsZero() {
				user_info.OutlookSubExpiresAt = user_info_found.OutlookSubExpiresAt
			} else if user_info.OutlookSubExpiresAt != user_info_found.OutlookSubExpiresAt {
				is_dirty = true
			}

			if user_info.OutlookSubID == "" {
				user_info.OutlookSubID = user_info_found.OutlookSubID
			} else if user_info.OutlookSubID != user_info_found.OutlookSubID {
				is_dirty = true
			}

			if user_info_found.Verified != verified {
				user_info.Verified = verified
			} else if user_info.Verified != user_info_found.Verified {
				is_dirty = true
			}

			if user_info_found.Admin != admin {
				user_info.Admin = admin
			} else if user_info.Admin != user_info_found.Admin {
				is_dirty = true
			}

			if user_info_found.IsOwner != is_owner {
				user_info.IsOwner = is_owner
			} else if user_info.IsOwner != user_info_found.IsOwner {
				is_dirty = true
			}

			if user_info_found.EmailVisibility != email_visibility {
				user_info.EmailVisibility = email_visibility
				is_dirty = true
			} else if user_info.EmailVisibility != user_info_found.EmailVisibility {
				is_dirty = true
			}
		}
	} else {
		if plain_password != "" {
			hashedPwd, _ := bcrypt.GenerateFromPassword([]byte(plain_password), bcrypt.DefaultCost)
			user_info.Password = string(hashedPwd)
		}
		is_dirty = true
	}

	if !is_dirty {
		e.logger.Info("No changes for user",
			"email", user_info.Email,
			"need_read", need_read)
		e.user_info = user_info
		return e.user_info, nil
	}

	err := sysdatastores.UpsertUser(e, user_info)
	if err != nil {
		log_id := sysdatastores.NextActivityLogID()
		error_msg := fmt.Sprintf("Failed creating user, user_name:%s, email:%s, err:%s, log_id:%d",
			user_info.UserName, user_info.Email, err, log_id)
		e.logger.Error("failed creating user (MID-20261210-52)",
			"email", user_info.Email,
			"error", err)

		sysdatastores.AddActivityLog(ApiTypes.ActivityLogDef{
			LogID:        log_id,
			ActivityName: ApiTypes.ActivityName_Auth,
			ActivityType: ApiTypes.ActivityType_DatabaseError,
			AppName:      ApiTypes.AppName_Auth,
			ModuleName:   ApiTypes.ModuleName_EmailAuth,
			ActivityMsg:  &error_msg,
			CallerLoc:    "SHD_EML_664"})

		return user_info, fmt.Errorf("%s", error_msg)
	}

	e.user_info = user_info
	return e.user_info, nil
}

func (e *echoContext) IsAuthenticated() *ApiTypes.UserInfo {
	if e.user_info != nil {
		return e.user_info
	}

	if e.user_checked {
		return nil
	}

	logger := e.logger
	if DefaultAuthenticator == nil {
		logger.Error("Default authenticator not set - auth middleware not initialized (MID-20261210-53)")
		return nil
	}

	// Note: DefaultAuthenticator(...) is a function pointer.
	// It is set to auth.go::IsAuthenticated(...) (due to circular importing)
	// 	- user_info not null: user logged in
	//	- user_info is null and err == nil: user not logged in
	//	- user_info is null and err != nil: error
	user_info, err := DefaultAuthenticator(e)
	if err != nil {
		log_id := sysdatastores.NextActivityLogID()
		error_msg := fmt.Sprintf("auth failed, err:%v, log_id:%d", err, log_id)
		sysdatastores.AddActivityLog(ApiTypes.ActivityLogDef{
			LogID:        log_id,
			ActivityName: ApiTypes.ActivityName_JimoRequest,
			ActivityType: ApiTypes.ActivityType_AuthFailure,
			AppName:      ApiTypes.AppName_RequestHandler,
			ModuleName:   ApiTypes.ModuleName_RequestHandler,
			ActivityMsg:  &error_msg,
			CallerLoc:    "SHD_RHD_065"})

		e.logger.Info("auth failed", "error", err, "log_id", log_id)
		return nil
	}

	if user_info == nil {
		logger.Warn("user not logged in (MID-20261210-54)")
	}

	e.user_info = user_info
	e.user_checked = true
	return e.user_info
}

func (e *echoContext) SendHTMLResp(errorHTML string) error {
	e.c.Response().Header().Set("Content-Type", "text/html; charset=utf-8")
	e.c.Response().WriteHeader(http.StatusBadRequest)
	_, err := e.c.Response().Write([]byte(errorHTML))
	return err
}

func (e *echoContext) Redirect(redirect_url string, status_code int) error {
	http.Redirect(e.c.Response(), e.c.Request(), redirect_url, status_code)
	return nil
}

func (e *echoContext) SendJSONResp(status_code int, json_resp map[string]interface{}) error {
	return e.c.JSON(status_code, json_resp)
}

func (e *echoContext) JSON(status_code int, json_resp map[string]interface{}) error {
	return e.c.JSON(status_code, json_resp)
}

func (e *echoContext) IsAuthed() bool {
	// Temporarily, return true
	return true
}

func (e *echoContext) GetCallFlow() string {
	if len(e.call_flow) <= 0 {
		return ""
	}

	// No call flow
	return strings.Join(e.call_flow, "->")
}

func (e *echoContext) PushCallFlow(loc string) string {
	e.call_flow = append(e.call_flow, loc)
	return strings.Join(e.call_flow, "->")
}

func (e *echoContext) PopCallFlow() string {
	if len(e.call_flow) <= 0 {
		return ""
	}
	e.call_flow = e.call_flow[:len(e.call_flow)-1]
	return strings.Join(e.call_flow, "->")
}
