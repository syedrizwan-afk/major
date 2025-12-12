package lectureupload

// lecture_upload_service.go
// A standalone Go module providing lecture CRUD, ordering and YouTube upload helpers.
// Designed to be registered from your main application.
// Use: import "your/module/path/lectureupload" and call lectureupload.RegisterRoutes(router, db, youtubeClient)

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

// Models
type Course struct {
	ID        uint           `gorm:"primaryKey" json:"id"`
	Code      string         `gorm:"uniqueIndex;size:64" json:"code"`
	Name      string         `json:"name"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	Lectures  []Lecture      `json:"-"`
}

type Lecture struct {
	ID          uint      `gorm:"primaryKey" json:"id"`
	CourseID    uint      `gorm:"index" json:"course_id"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Order       int       `gorm:"index" json:"order"` // ordering within a course
	FilePath    string    `json:"file_path"`          // local path or object storage key
	YouTubeID   string    `json:"youtube_id"`
	Privacy     string    `json:"privacy"` // e.g. "unlisted", "private", "public"
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// YouTubeUploader is an interface so the main app can plug any implementation (mock for tests).
type YouTubeUploader interface {
	// Upload returns youtube video id, and any error.
	Upload(ctx context.Context, filePath, title, description, privacy string) (videoID string, err error)
}

// RegisterRoutes registers HTTP handlers onto the given Gin router.
// - db: a *gorm.DB instance
// - uploader: an implementation of YouTubeUploader (can be nil if you only want CRUD locally)
func RegisterRoutes(r *gin.Engine, db *gorm.DB, uploader YouTubeUploader) {
	svc := &service{db: db, uploader: uploader}
	grp := r.Group("/api/v1/lectures")

	grp.POST("/", svc.createLecture)          // create (with file upload)
	grp.GET("/:id", svc.getLecture)           // read single
	grp.PUT("/:id", svc.updateLecture)       // update metadata (title/desc/order)
	grp.DELETE("/:id", svc.deleteLecture)    // delete
	grp.GET("/course/:course_id", svc.listByCourse) // list by course (ordered)
	grp.POST("/reorder", svc.reorder)        // reorder multiple lectures for a course
	grp.POST("/:id/upload_youtube", svc.uploadToYouTube) // trigger YouTube upload for a lecture
}

// service holds dependencies
type service struct {
	db       *gorm.DB
	uploader YouTubeUploader
}

// InitializeSchema is a helper to auto-migrate models. Call this from your main.
func InitializeSchema(db *gorm.DB) error {
	return db.AutoMigrate(&Course{}, &Lecture{})
}

// -------- Handlers --------

// createLecture: expects multipart form with fields: course_id (uint), title, description, file (video)
// Validates that course exists and associates the lecture. Sets order = max(order)+1 for that course.
func (s *service) createLecture(c *gin.Context) {
	courseIDStr := c.PostForm("course_id")
	title := c.PostForm("title")
	desc := c.PostForm("description")

	if courseIDStr == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "course_id is required"})
		return
	}
	courseID, err := strconv.ParseUint(courseIDStr, 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid course_id"})
		return
	}

	// ensure course exists
	var course Course
	if err := s.db.First(&course, uint(courseID)).Error; err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "course not found"})
		return
	}

	// handle file
	file, header, err := c.Request.FormFile("file")
	var savedPath string
	if err == nil {
		savedPath, err = saveUploadedFile(file, header)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to save file: " + err.Error()})
			return
		}
	}

	// determine order: max+1
	var maxOrder int
	s.db.Model(&Lecture{}).Where("course_id = ?", course.ID).Select("COALESCE(MAX(`order`),0)").Scan(&maxOrder)
	lecture := Lecture{
		CourseID:    uint(courseID),
		Title:       title,
		Description: desc,
		Order:       maxOrder + 1,
		FilePath:    savedPath,
		Privacy:     "unlisted",
	}

	if err := s.db.Create(&lecture).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "cannot create lecture"})
		return
	}

	c.JSON(http.StatusCreated, lecture)
}

// getLecture: return lecture by id
func (s *service) getLecture(c *gin.Context) {
	idStr := c.Param("id")
	id, _ := strconv.ParseUint(idStr, 10, 64)
	var lec Lecture
	if err := s.db.First(&lec, uint(id)).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "lecture not found"})
		return
	}
	c.JSON(http.StatusOK, lec)
}

// updateLecture: allow updating title, description, and privacy. Also allow changing order via reorder endpoint.
func (s *service) updateLecture(c *gin.Context) {
	idStr := c.Param("id")
	id, _ := strconv.ParseUint(idStr, 10, 64)
	var lec Lecture
	if err := s.db.First(&lec, uint(id)).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "lecture not found"})
		return
	}

	var body struct {
		Title       *string `json:"title"`
		Description *string `json:"description"`
		Privacy     *string `json:"privacy"` // unlisted/private/public
	}
	if err := c.BindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid json"})
		return
	}

	if body.Title != nil {
		lec.Title = *body.Title
	}
	if body.Description != nil {
		lec.Description = *body.Description
	}
	if body.Privacy != nil {
		lec.Privacy = *body.Privacy
	}

	if err := s.db.Save(&lec).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to update"})
		return
	}
	c.JSON(http.StatusOK, lec)
}

// deleteLecture: removes DB row and optionally deletes local file
func (s *service) deleteLecture(c *gin.Context) {
	idStr := c.Param("id")
	id, _ := strconv.ParseUint(idStr, 10, 64)
	var lec Lecture
	if err := s.db.First(&lec, uint(id)).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "lecture not found"})
		return
	}

	// delete file if exists
	if lec.FilePath != "" {
		_ = os.Remove(lec.FilePath)
	}

	if err := s.db.Delete(&lec).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to delete"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "deleted"})
}

// listByCourse: lists lectures for a course ordered by 'order'
func (s *service) listByCourse(c *gin.Context) {
	cidStr := c.Param("course_id")
	cid, err := strconv.ParseUint(cidStr, 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid course id"})
		return
	}

	var lectures []Lecture
	if err := s.db.Where("course_id = ?", uint(cid)).Order("`order` asc").Find(&lectures).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	c.JSON(http.StatusOK, lectures)
}

// reorder: accepts JSON { course_id: number, order: [{lecture_id: number, order: number}, ...] }
// It validates that all provided lectures belong to the course before applying updates in a transaction.
func (s *service) reorder(c *gin.Context) {
	var body struct {
		CourseID uint `json:"course_id"`
		Order    []struct {
			LectureID uint `json:"lecture_id"`
			Order     int  `json:"order"`
		} `json:"order"`
	}
	if err := c.BindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "bad payload"})
		return
	}

	// validate
	var count int64
	s.db.Model(&Lecture{}).Where("course_id = ? AND id IN ?", body.CourseID, extractIDs(body.Order)).Count(&count)
	if int(count) != len(body.Order) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "one or more lectures do not belong to the course"})
		return
	}

	tx := s.db.Begin()
	for _, item := range body.Order {
		if err := tx.Model(&Lecture{}).Where("id = ?", item.LectureID).Update("`order`", item.Order).Error; err != nil {
			tx.Rollback()
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to update order"})
			return
		}
	}
	tx.Commit()
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

// uploadToYouTube: triggers upload via YouTubeUploader for a previously created lecture that has FilePath
// After successful upload, stores YouTubeID and privacy status in DB.
func (s *service) uploadToYouTube(c *gin.Context) {
	if s.uploader == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "youtube uploader not configured on server"})
		return
	}
	idStr := c.Param("id")
	id, _ := strconv.ParseUint(idStr, 10, 64)
	var lec Lecture
	if err := s.db.First(&lec, uint(id)).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "lecture not found"})
		return
	}
	if lec.FilePath == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "no video file attached to lecture"})
		return
	}

	ctx := c.Request.Context()
	videoID, err := s.uploader.Upload(ctx, lec.FilePath, lec.Title, lec.Description, lec.Privacy)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "youtube upload failed: " + err.Error()})
		return
	}

	lec.YouTubeID = videoID
	if err := s.db.Save(&lec).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to save youtube id"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"youtube_id": videoID})
}

// -------- Helper functions --------

func saveUploadedFile(file multipart.File, header *multipart.FileHeader) (string, error) {
	defer file.Close()
	// ensure uploads dir exists
	_ = os.MkdirAll("uploads", 0o755)
	fname := fmt.Sprintf("uploads/%d_%s", time.Now().UnixNano(), filepath.Base(header.Filename))
	out, err := os.Create(fname)
	if err != nil {
		return "", err
	}
	defer out.Close()
	_, err = io.Copy(out, file)
	if err != nil {
		return "", err
	}
	return fname, nil
}

func extractIDs(items []struct {
	LectureID uint `json:"lecture_id"`
	Order     int  `json:"order"`
}) []uint {
	ids := make([]uint, 0, len(items))
	for _, it := range items {
		ids = append(ids, it.LectureID)
	}
	return ids
}

// -------- Example YouTubeUploader implementation (skeleton) --------
// This is a stub showing how you would wire in a real YouTube client.
// Put real implementation in your main package where you have OAuth2 tokens.

type YouTubeUploaderStub struct{}

func (y *YouTubeUploaderStub) Upload(ctx context.Context, filePath, title, description, privacy string) (string, error) {
	// NOTE:
	// - For "private" privacy on YouTube, playback is restricted to authorized Google accounts.
	//   If you want your platform to play videos for arbitrary users, prefer "unlisted" and use
	//   the stored video id to embed via YouTube iframe API on your site.
	// - A real implementation would use google.golang.org/api/youtube/v3 and oauth2 client.
	//   Example steps:
	//     1. Create youtube.Service with oauth2 Client
	//     2. Create videos.insert call with part=snippet,status and set status.privacyStatus
	//     3. Open file and call Upload.
	//     4. Return the video id.

	// Here we just simulate an upload delay and return a fake id.
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(2 * time.Second):
	}
	return "YT_FAKE_VIDEO_" + strconv.FormatInt(time.Now().Unix(), 10), nil
}

// -------- Small example to create DB connection (not run here) --------
func exampleOpenDB() (*gorm.DB, error) {
	dsn := os.Getenv("MYSQL_DSN") // user:pass@tcp(host:port)/dbname?parseTime=true
	if dsn == "" {
		return nil, errors.New("MYSQL_DSN not set")
	}
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{})
	if err != nil {
		return nil, err
	}
	return db, nil
}
