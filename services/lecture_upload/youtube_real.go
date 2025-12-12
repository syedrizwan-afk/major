package lectureupload

// youtube_real.go
//
// Real YouTube uploader implementation using OAuth2 refresh token and
// google.golang.org/api/youtube/v3.
//
// Usage (env vars):
//   YT_CLIENT_ID        - OAuth2 client id
//   YT_CLIENT_SECRET    - OAuth2 client secret
//   YT_REFRESH_TOKEN    - OAuth2 refresh token (obtained once via OAuth flow)
//   YT_OAUTH_REDIRECT   - optional redirect url used while obtaining refresh token
//
// NOTE: The uploader requires the OAuth2 refresh token to be previously obtained
// with the scope: https://www.googleapis.com/auth/youtube.upload
// See comments below for obtaining the refresh token.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"google.golang.org/api/option"
	"google.golang.org/api/youtube/v3"
)

// YouTubeUploaderReal implements the YouTubeUploader interface.
type YouTubeUploaderReal struct {
	svc *youtube.Service
}

// NewYouTubeUploader creates a real uploader given OAuth2 credentials and a refresh token.
// clientID, clientSecret: from Google Cloud OAuth2 credentials
// refreshToken: the long-lived refresh token for your Google account that has youtube.upload scope
func NewYouTubeUploader(ctx context.Context, clientID, clientSecret, refreshToken, redirectURL string) (*YouTubeUploaderReal, error) {
	if clientID == "" || clientSecret == "" || refreshToken == "" {
		return nil, errors.New("clientID, clientSecret and refreshToken are required")
	}

	conf := &oauth2.Config{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		Scopes:       []string{youtube.YoutubeUploadScope},
		Endpoint:     google.Endpoint,
	}
	if redirectURL != "" {
		conf.RedirectURL = redirectURL
	}

	// Create a token that only contains the refresh token. The TokenSource will
	// use it to obtain access tokens as needed.
	tok := &oauth2.Token{
		RefreshToken: refreshToken,
		Expiry:       time.Now().Add(-time.Hour), // force refresh on first request
	}

	// TokenSource that will automatically refresh using the refresh token
	ts := conf.TokenSource(ctx, tok)
	// create an HTTP client that uses this token source
	httpClient := oauth2.NewClient(ctx, ts)

	// create youtube service with the HTTP client
	svc, err := youtube.NewService(ctx, option.WithHTTPClient(httpClient))
	if err != nil {
		return nil, fmt.Errorf("youtube.NewService: %w", err)
	}

	return &YouTubeUploaderReal{svc: svc}, nil
}

// NewYouTubeUploaderFromEnv reads credentials from environment variables and constructs uploader.
// Env vars:
//
//	YT_CLIENT_ID, YT_CLIENT_SECRET, YT_REFRESH_TOKEN, YT_OAUTH_REDIRECT (optional)
func NewYouTubeUploaderFromEnv(ctx context.Context) (*YouTubeUploaderReal, error) {
	clientID := os.Getenv("YT_CLIENT_ID")
	clientSecret := os.Getenv("YT_CLIENT_SECRET")
	refreshToken := os.Getenv("YT_REFRESH_TOKEN")
	redirectURL := os.Getenv("YT_OAUTH_REDIRECT")
	return NewYouTubeUploader(ctx, clientID, clientSecret, refreshToken, redirectURL)
}

// Upload performs the upload. Returns the YouTube video ID on success.
func (y *YouTubeUploaderReal) Upload(ctx context.Context, filePath, title, description, privacy string) (string, error) {
	if y == nil || y.svc == nil {
		return "", errors.New("youtube service not initialized")
	}
	if filePath == "" {
		return "", errors.New("filePath is required")
	}
	if privacy == "" {
		// YouTube privacy options: "private", "unlisted", "public"
		privacy = "unlisted"
	}

	f, err := os.Open(filePath)
	if err != nil {
		return "", fmt.Errorf("open file: %w", err)
	}
	defer f.Close()

	// Prepare video resource
	video := &youtube.Video{
		Snippet: &youtube.VideoSnippet{
			Title:       title,
			Description: description,
		},
		Status: &youtube.VideoStatus{
			PrivacyStatus: privacy,
		},
	}

	// The Insert call supports resumable uploads for large files.
	call := y.svc.Videos.Insert([]string{"snippet", "status"}, video)

	// Set a contextual timeout if desired (optional)
	// ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	// defer cancel()

	resp, err := call.Media(f).Do()
	if err != nil {
		// The error from Google API will often contain details; return it.
		return "", fmt.Errorf("youtube upload failed: %w", err)
	}
	if resp == nil || resp.Id == "" {
		return "", errors.New("youtube upload returned empty response")
	}

	return resp.Id, nil
}

// ---------- Helper: obtain a refresh token (manual steps) ----------
//
// 1) In Google Cloud Console, create OAuth 2.0 Client ID (type: External or Internal depending on your setup).
//    Obtain client_id and client_secret.
//
// 2) Build an OAuth URL with scope youtube.upload, e.g.:
//    https://accounts.google.com/o/oauth2/auth?client_id=YOUR_CLIENT_ID&redirect_uri=YOUR_REDIRECT&scope=https://www.googleapis.com/auth/youtube.upload&response_type=code&access_type=offline&prompt=consent
//
//    - access_type=offline is required to receive a refresh token.
//    - prompt=consent forces returning a refresh token even for previously consented accounts.
//
// 3) Visit the URL in a browser, authorize, and you'll be redirected to your redirect URL with ?code=AUTH_CODE
//
// 4) Exchange AUTH_CODE for tokens using an HTTP POST to https://oauth2.googleapis.com/token
//    Payload: client_id, client_secret, redirect_uri, grant_type=authorization_code, code=AUTH_CODE
//
// 5) The response contains access_token and refresh_token. Save refresh_token securely (this is what we need).
//
// Alternatively implement a tiny OAuth flow in your app to generate the refresh token.
//
// Security note: treat client_secret and refresh_token as sensitive secrets (do NOT commit to public repos).
//
// ------------------------------------------------------------------
