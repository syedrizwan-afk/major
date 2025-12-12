// main.go
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/ayushwar/major/database"
	"github.com/ayushwar/major/routes"
	"github.com/gin-gonic/gin"
	"github.com/joho/godotenv"

	// lecture upload package in your repo (you used this import earlier)
	lectureupload "github.com/ayushwar/major/services/lecture_upload"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

func init() {
	// load .env if present (no fatal if missing)
	if err := godotenv.Load(); err != nil {
		log.Println("NOTE: No .env file found or unable to load. Falling back to environment variables.")
	}
}

func main() {
	log.SetFlags(log.LstdFlags | log.Lshortfile)

	// If you have package-level initialization in database package, call it.
	// Keep this so existing logic in database.ConnectDB() (if any) still runs.
	// If ConnectDB returns nothing, it's fine — we call it just for side-effects.
	// If your package uses a different function name, you can remove this line.
	database.ConnectDB()

	// Create a Gin router (single router for the app)
	server := gin.Default()

	// Register your existing app routes (keep behavior unchanged)
	// This function existed in your original main.go — keep it.
	routes.RegisterRoutes(server)

	// -----------------------------------------------------------------
	// Create a gorm *DB for the lectureupload service.
	// Some code paths use your database package; lectureupload.RegisterRoutes
	// expects a *gorm.DB, so we open one using MYSQL_DSN here.
	// -----------------------------------------------------------------
	dsn := os.Getenv("MYSQL_DSN")
	if dsn == "" {
		log.Fatal("MYSQL_DSN is required. Example: user:pass@tcp(127.0.0.1:3306)/major_db?parseTime=true")
	}

	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{})
	if err != nil {
		log.Fatalf("failed to open gorm DB: %v", err)
	}
	// optional: tune pool
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(20)
		sqlDB.SetMaxIdleConns(5)
		sqlDB.SetConnMaxLifetime(30 * time.Minute)
	}

	// Initialize lectureupload DB schema (Course, Lecture)
	if err := lectureupload.InitializeSchema(db); err != nil {
		log.Fatalf("lectureupload auto-migrate failed: %v", err)
	}
	fmt.Println("lectureupload schema migrated")

	// -----------------------------------------------------------------
	// Initialize YouTube uploader (real if env present, otherwise fallback to stub)
	// -----------------------------------------------------------------
	ctx := context.Background()
	var uploader lectureupload.YouTubeUploader
	yt, err := lectureupload.NewYouTubeUploaderFromEnv(ctx)
	if err != nil {
		// If we cannot initialize the real uploader (no env or module fetch issues),
		// we use the stub so the server still runs and CRUD works for local dev.
		fmt.Println("Warning: NewYouTubeUploaderFromEnv failed — using stub uploader:", err)
		uploader = &lectureupload.YouTubeUploaderStub{}
	} else {
		uploader = yt
		fmt.Println("YouTube uploader (real) initialized")
	}

	// Register lecture-upload endpoints on the same server
	lectureupload.RegisterRoutes(server, db, uploader)

	// Start server
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	addr := ":" + port
	log.Printf("Server starting on http://localhost%s\n", addr)
	if err := server.Run(addr); err != nil {
		log.Fatalf("server failed: %v", err)
	}
}
