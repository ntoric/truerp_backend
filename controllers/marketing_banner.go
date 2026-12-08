package controllers

import (
	"net/http"

	"truerp/models"
	"truerp/services"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// marketingBannerMaxBytes caps uploaded campaign banners at 5 MB, the
// WhatsApp Cloud API limit for image headers.
const marketingBannerMaxBytes = 5 << 20

// UploadMarketingBanner stores a campaign banner image and returns its public
// URL, which the editor puts in the campaign's image_url.
// POST /api/v1/marketing/banner (multipart field "image").
func UploadMarketingBanner(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	file, err := c.FormFile("image")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "No file uploaded"})
		return
	}
	if !isValidImageFile(file) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid file type. Only JPG, PNG, GIF, and WebP are allowed"})
		return
	}
	if file.Size > marketingBannerMaxBytes {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Image is too large. The limit is 5 MB"})
		return
	}

	storageService := services.GetDefaultStorageService()
	filePath := "marketing/" + services.GenerateUniquePath(file.Filename)
	publicURL, err := storageService.UploadFile(file, filePath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to upload file"})
		return
	}

	mediaFile := models.MediaFile{
		ID:           uuid.New(),
		UserID:       userID,
		FileName:     filePath,
		OriginalName: file.Filename,
		FilePath:     filePath,
		FileSize:     file.Size,
		MimeType:     file.Header.Get("Content-Type"),
		StorageType:  string(services.GetStorageConfig().Type),
		PublicURL:    publicURL,
		EntityType:   "marketing_banner",
	}
	if err := utils.DB.Create(&mediaFile).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create media record"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"image_url": publicURL})
}
