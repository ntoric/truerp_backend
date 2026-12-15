package controllers

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"time"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pquerna/otp/totp"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

type RegisterInput struct {
	Name     string `json:"name" binding:"required"`
	Email    string `json:"email" binding:"required,email"`
	Password string `json:"password" binding:"required,min=6"`
	Phone    string `json:"phone"`
}

type LoginInput struct {
	Email    string `json:"email" binding:"required,email"`
	Password string `json:"password" binding:"required"`
	TotpCode string `json:"totp_code"`
}

type ForgotPasswordInput struct {
	Email string `json:"email" binding:"required,email"`
}

type VerifyResetOTPInput struct {
	Email string `json:"email" binding:"required,email"`
	OTP   string `json:"otp" binding:"required"`
}

type ResetPasswordInput struct {
	Email       string `json:"email" binding:"required,email"`
	OTP         string `json:"otp" binding:"required"`
	NewPassword string `json:"new_password" binding:"required,min=6"`
}

const passwordResetOTPTTL = 15 * time.Minute

func authValidationError(c *gin.Context, fields map[string]string) {
	message := "Please fix the highlighted fields"
	for _, msg := range fields {
		message = msg
		break
	}
	c.JSON(http.StatusBadRequest, gin.H{"error": message, "fields": fields})
}

func hashPasswordResetToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func generatePasswordResetOTP() (string, error) {
	buf := make([]byte, 4)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	n := binary.BigEndian.Uint32(buf) % 1000000
	return fmt.Sprintf("%06d", n), nil
}

func findUserByPasswordResetOTP(email, otp string) (*models.User, error) {
	email, emailErr := utils.ValidateAuthEmail(email)
	if emailErr != "" {
		return nil, gorm.ErrRecordNotFound
	}
	otp = utils.NormalizeAuthOTP(otp)
	if otp == "" {
		return nil, gorm.ErrRecordNotFound
	}

	otpHash := hashPasswordResetToken(otp)
	var user models.User
	err := utils.DB.Where(
		"email = ? AND password_reset_token_hash = ? AND password_reset_expires_at > ?",
		email, otpHash, time.Now(),
	).First(&user).Error
	if err != nil {
		return nil, err
	}
	return &user, nil
}

func generateTemporaryPassword() (string, error) {
	const chars = "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	const length = 12
	random := make([]byte, length)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	out := make([]byte, length)
	for i := range out {
		out[i] = chars[int(random[i])%len(chars)]
	}
	return string(out), nil
}

func ForgotPassword(c *gin.Context) {
	var input ForgotPasswordInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	fields := map[string]string{}
	email, emailErr := utils.ValidateAuthEmail(input.Email)
	if emailErr != "" {
		fields["email"] = emailErr
	}
	if len(fields) > 0 {
		authValidationError(c, fields)
		return
	}

	var user models.User
	err := utils.DB.Where("email = ?", email).First(&user).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			c.JSON(http.StatusNotFound, gin.H{"error": "No account found with this email address"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error"})
		return
	}

	if !user.IsActive {
		c.JSON(http.StatusForbidden, gin.H{"error": "This account is deactivated. Contact your administrator."})
		return
	}

	otp, genErr := generatePasswordResetOTP()
	if genErr != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to generate verification code"})
		return
	}

	expiresAt := time.Now().Add(passwordResetOTPTTL)
	otpHash := hashPasswordResetToken(otp)
	if updateErr := utils.DB.Model(&user).Updates(map[string]interface{}{
		"password_reset_token_hash": otpHash,
		"password_reset_expires_at": expiresAt,
	}).Error; updateErr != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save verification code"})
		return
	}

	if utils.EmailConfigured() {
		if sendErr := utils.SendPasswordResetOTPEmail(user.Email, otp); sendErr != nil {
			utils.LogPasswordResetOTP(user.Email, otp)
		}
	} else {
		utils.LogPasswordResetOTP(user.Email, otp)
	}

	CreateAuditLog(
		user.ID,
		user.Name,
		"forgot_password",
		"user",
		&user.ID,
		user.Email,
		"Password reset OTP requested",
		c.ClientIP(),
		c.GetHeader("User-Agent"),
		nil,
		"success",
		"",
	)

	c.JSON(http.StatusOK, gin.H{
		"message": "A 6-digit verification code has been sent to your email.",
	})
}

func VerifyResetOTP(c *gin.Context) {
	var input VerifyResetOTPInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	fields := map[string]string{}
	email, emailErr := utils.ValidateAuthEmail(input.Email)
	if emailErr != "" {
		fields["email"] = emailErr
	}
	if otpErr := utils.ValidateAuthResetOTP(input.OTP); otpErr != "" {
		fields["otp"] = otpErr
	}
	if len(fields) > 0 {
		authValidationError(c, fields)
		return
	}

	user, err := findUserByPasswordResetOTP(email, input.OTP)
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid or expired verification code", "fields": gin.H{"otp": "Invalid or expired verification code"}})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error"})
		return
	}

	if !user.IsActive {
		c.JSON(http.StatusForbidden, gin.H{"error": "Account is deactivated"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Verification code confirmed"})
}

func ResetPassword(c *gin.Context) {
	var input ResetPasswordInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	fields := map[string]string{}
	email, emailErr := utils.ValidateAuthEmail(input.Email)
	if emailErr != "" {
		fields["email"] = emailErr
	}
	if otpErr := utils.ValidateAuthResetOTP(input.OTP); otpErr != "" {
		fields["otp"] = otpErr
	}
	if pwdErr := utils.ValidateAuthPassword(input.NewPassword); pwdErr != "" {
		fields["new_password"] = pwdErr
	}
	if len(fields) > 0 {
		authValidationError(c, fields)
		return
	}

	user, err := findUserByPasswordResetOTP(email, input.OTP)
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid or expired verification code", "fields": gin.H{"otp": "Invalid or expired verification code"}})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error"})
		return
	}

	if !user.IsActive {
		c.JSON(http.StatusForbidden, gin.H{"error": "Account is deactivated"})
		return
	}

	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(input.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to hash password"})
		return
	}

	if err := utils.DB.Model(&user).Updates(map[string]interface{}{
		"password":                  string(hashedPassword),
		"password_reset_token_hash": "",
		"password_reset_expires_at": nil,
	}).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update password"})
		return
	}

	CreateAuditLog(
		user.ID,
		user.Name,
		"reset_password",
		"user",
		&user.ID,
		user.Email,
		"Password reset via email OTP",
		c.ClientIP(),
		c.GetHeader("User-Agent"),
		nil,
		"success",
		"",
	)

	c.JSON(http.StatusOK, gin.H{"message": "Password reset successfully. You can now log in with your new password."})
}

func Register(c *gin.Context) {
	var input RegisterInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	fields := map[string]string{}
	name, nameErr := utils.ValidateAuthName(input.Name)
	if nameErr != "" {
		fields["name"] = nameErr
	}
	email, emailErr := utils.ValidateAuthEmail(input.Email)
	if emailErr != "" {
		fields["email"] = emailErr
	}
	if passwordErr := utils.ValidateAuthPassword(input.Password); passwordErr != "" {
		fields["password"] = passwordErr
	}
	phone, phoneErr := utils.ValidateAuthPhone(input.Phone)
	if phoneErr != "" {
		fields["phone"] = phoneErr
	}
	if len(fields) > 0 {
		authValidationError(c, fields)
		return
	}

	var existingUser models.User
	if err := utils.DB.Where("email = ?", email).First(&existingUser).Error; err == nil {
		c.JSON(http.StatusConflict, gin.H{"error": "Email already registered", "fields": gin.H{"email": "Email already registered"}})
		return
	}

	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(input.Password), bcrypt.DefaultCost)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to hash password"})
		return
	}

	user := models.User{
		ID:       uuid.New(),
		Name:     name,
		Email:    email,
		Password: string(hashedPassword),
		Phone:    phone,
		Role:     "owner",
	}

	var store models.Store
	err = utils.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&user).Error; err != nil {
			return err
		}
		if err := EnsureDefaultChartOfAccounts(tx, user.ID); err != nil {
			return err
		}
		business := models.Business{
			ID:     uuid.New(),
			UserID: user.ID,
			Name:   name + "'s Business",
		}
		if err := tx.Create(&business).Error; err != nil {
			return err
		}
		utils.EnsureDefaultRoles(tx, user.ID)
		if err := utils.EnsureDefaultCategories(tx, user.ID); err != nil {
			return err
		}
		if err := utils.EnsureDefaultVendor(tx, user.ID); err != nil {
			return err
		}

		code := utils.UniqueStoreCode(tx, utils.NormalizeStoreCode("", name+" Store"))
		store = models.Store{
			ID:          uuid.New(),
			Name:        name + "'s Store",
			Code:        code,
			OwnerUserID: user.ID,
			IsActive:    true,
		}
		if err := tx.Create(&store).Error; err != nil {
			return err
		}
		return tx.Model(&user).Updates(map[string]interface{}{
			"store_id": store.ID,
		}).Error
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create user"})
		return
	}
	user.StoreID = &store.ID

	token, err := utils.GenerateToken(user.ID, user.Name, user.Email, user.Role, user.StoreID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to generate token"})
		return
	}

	// Log registration
	CreateAuditLog(
		user.ID,
		user.Name,
		"register",
		"user",
		&user.ID,
		user.Email,
		"User registered new account",
		c.ClientIP(),
		c.GetHeader("User-Agent"),
		nil,
		"success",
		"",
	)

	c.JSON(http.StatusCreated, gin.H{
		"token": token,
		"user": gin.H{
			"id":                 user.ID,
			"name":               user.Name,
			"email":              user.Email,
			"phone":              user.Phone,
			"role":               user.Role,
			"store_id":           user.StoreID,
			"two_factor_enabled": user.TwoFactorEnabled,
		},
		"store": utils.StorePublicJSON(store),
	})
}

func Login(c *gin.Context) {
	var input LoginInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	fields := map[string]string{}
	email, emailErr := utils.ValidateAuthEmail(input.Email)
	if emailErr != "" {
		fields["email"] = emailErr
	}
	if input.Password == "" {
		fields["password"] = "Password is required"
	}
	if len(fields) > 0 {
		authValidationError(c, fields)
		return
	}

	var user models.User
	if err := utils.DB.Where("email = ?", email).First(&user).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid email or password"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error"})
		return
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.Password), []byte(input.Password)); err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid email or password"})
		return
	}

	if !user.IsActive {
		c.JSON(http.StatusForbidden, gin.H{"error": "Account is deactivated"})
		return
	}

	if user.TwoFactorEnabled {
		if input.TotpCode == "" {
			c.JSON(http.StatusUnauthorized, gin.H{
				"error":        "Two-factor authentication code required",
				"requires_2fa": true,
			})
			return
		}
		if totpErr := utils.ValidateAuthTotpCode(input.TotpCode); totpErr != "" {
			c.JSON(http.StatusBadRequest, gin.H{
				"error":  totpErr,
				"fields": gin.H{"totp_code": totpErr},
			})
			return
		}
		if !totp.Validate(input.TotpCode, user.TotpSecret) {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid two-factor code"})
			return
		}
	}

	if !utils.IsSuperAdminRole(user.Role) && user.StoreID == nil {
		c.JSON(http.StatusForbidden, gin.H{"error": "No store assigned. Contact your administrator."})
		return
	}

	token, err := utils.GenerateToken(user.ID, user.Name, user.Email, user.Role, user.StoreID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to generate token"})
		return
	}

	// Log login
	CreateAuditLog(
		user.ID,
		user.Name,
		"login",
		"user",
		&user.ID,
		user.Email,
		"User logged in",
		c.ClientIP(),
		c.GetHeader("User-Agent"),
		nil,
		"success",
		"",
	)

	resp := gin.H{
		"token": token,
		"user": gin.H{
			"id":                   user.ID,
			"name":                 user.Name,
			"email":                user.Email,
			"phone":                user.Phone,
			"role":                 user.Role,
			"store_id":             user.StoreID,
			"two_factor_enabled":   user.TwoFactorEnabled,
			"must_change_password": user.MustChangePassword,
		},
	}
	addRolesFor(resp["user"].(gin.H), user)
	if user.MustChangePassword {
		resp["requires_password_change"] = true
	}

	if user.StoreID != nil {
		if store, storeErr := utils.FindStoreByID(utils.DB, *user.StoreID); storeErr == nil {
			resp["store"] = utils.StorePublicJSON(store)
		}
	} else if utils.IsSuperAdminRole(user.Role) {
		var stores []models.Store
		utils.DB.Where("is_active = ?", true).Order("name ASC").Find(&stores)
		list := make([]gin.H, 0, len(stores))
		for _, s := range stores {
			list = append(list, gin.H(utils.StorePublicJSON(s)))
		}
		resp["stores"] = list
		if len(stores) > 0 {
			resp["store"] = utils.StorePublicJSON(stores[0])
		}
	}

	c.JSON(http.StatusOK, resp)
}

// RefreshToken trades a still-valid session token for a new one, so clients
// that stay open (the desktop app, POS terminals) are not signed out when the
// original token reaches its expiry. OAuth and portal tokens cannot renew here.
func RefreshToken(c *gin.Context) {
	if _, isOAuth := c.Get("oauth_scope"); isOAuth || c.GetString("role") == "portal" {
		c.JSON(http.StatusForbidden, gin.H{"error": "This token cannot be refreshed"})
		return
	}

	var user models.User
	if err := utils.DB.Select("id", "name", "email", "role", "store_id", "is_active").
		First(&user, "id = ?", actorUserID(c)).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "User not found"})
			return
		}
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Could not refresh session, please retry"})
		return
	}
	if !user.IsActive {
		c.JSON(http.StatusForbidden, gin.H{"error": "Account is deactivated"})
		return
	}

	token, err := utils.GenerateToken(user.ID, user.Name, user.Email, user.Role, user.StoreID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to generate token"})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"token":      token,
		"expires_at": time.Now().Add(utils.SessionTokenTTL()).UTC().Format(time.RFC3339),
	})
}

func GetProfile(c *gin.Context) {
	userID := actorUserID(c)

	var user models.User
	if err := utils.DB.Preload("Business").First(&user, "id = ?", userID).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
		return
	}

	resp := gin.H{
		"id":                   user.ID,
		"name":                 user.Name,
		"email":                user.Email,
		"phone":                user.Phone,
		"role":                 user.Role,
		"store_id":             user.StoreID,
		"two_factor_enabled":   user.TwoFactorEnabled,
		"must_change_password": user.MustChangePassword,
		"business":             user.Business,
	}
	addRolesFor(resp, user)

	if storeID, ok := currentStoreID(c); ok {
		if store, err := utils.FindStoreByID(utils.DB, storeID); err == nil {
			resp["active_store"] = utils.StorePublicJSON(store)
			resp["store_id"] = store.ID
		}
	} else if user.StoreID != nil {
		if store, err := utils.FindStoreByID(utils.DB, *user.StoreID); err == nil {
			resp["active_store"] = utils.StorePublicJSON(store)
		}
	}

	if utils.IsSuperAdminRole(user.Role) {
		var stores []models.Store
		utils.DB.Where("is_active = ?", true).Order("name ASC").Find(&stores)
		list := make([]gin.H, 0, len(stores))
		for _, s := range stores {
			list = append(list, gin.H(utils.StorePublicJSON(s)))
		}
		resp["stores"] = list
		resp["can_switch_stores"] = true
	} else {
		ids := utils.AssignedStoreIDs(utils.DB, user.ID, user.StoreID)
		var stores []models.Store
		if len(ids) > 0 {
			utils.DB.Where("id IN ? AND is_active = ?", ids, true).Order("name ASC").Find(&stores)
		}
		list := make([]gin.H, 0, len(stores))
		for _, s := range stores {
			list = append(list, gin.H(utils.StorePublicJSON(s)))
		}
		resp["stores"] = list
		resp["can_switch_stores"] = len(stores) > 1
	}

	if scope, ok := c.Get("user_id"); ok {
		if ownerID, ok := scope.(uuid.UUID); ok {
			if access, err := utils.LoadAccess(utils.DB, user.ID, ownerID); err == nil {
				resp["permissions"] = access.Keys()
			}
		}
	}

	c.JSON(http.StatusOK, resp)
}

func UpdateProfile(c *gin.Context) {
	userID := actorUserID(c)

	var input struct {
		Name  string `json:"name"`
		Phone string `json:"phone"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if err := utils.DB.Model(&models.User{}).Where("id = ?", userID).Updates(map[string]interface{}{
		"name":  input.Name,
		"phone": input.Phone,
	}).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update profile"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Profile updated successfully"})
}

// SetPassword lets a user set a new password when MustChangePassword is true (no current password required).
func SetPassword(c *gin.Context) {
	userID := actorUserID(c)

	var user models.User
	if err := utils.DB.First(&user, "id = ?", userID).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
		return
	}

	if !user.MustChangePassword {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Password change is not required for this account"})
		return
	}

	var input struct {
		NewPassword string `json:"new_password" binding:"required,min=6"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if pwdErr := utils.ValidateAuthPassword(input.NewPassword); pwdErr != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": pwdErr, "fields": gin.H{"new_password": pwdErr}})
		return
	}

	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(input.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to hash password"})
		return
	}

	if err := utils.DB.Model(&user).Updates(map[string]interface{}{
		"password":                  string(hashedPassword),
		"must_change_password":      false,
		"password_reset_token_hash": "",
		"password_reset_expires_at": nil,
	}).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update password"})
		return
	}

	CreateAuditLog(
		userID,
		user.Name,
		"update",
		"user",
		&userID,
		user.Email,
		"User set new password after temporary login",
		c.ClientIP(),
		c.GetHeader("User-Agent"),
		nil,
		"success",
		"",
	)

	c.JSON(http.StatusOK, gin.H{"message": "Password updated successfully"})
}
