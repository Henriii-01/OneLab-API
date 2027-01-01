package fileService

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/HTMLuke/OneLab-API/secretProvider"
)

// ImmichService handles sending photos and videos to Immich.
type ImmichService struct {
	checkURL     string
	addUrl       string
	getUrl       string
	apiLookupUrl string
	apiKey       string
	logger       *slog.Logger
}

type ImmichFileResponse struct {
	ID               string `json:"id"`
	OriginalFileName string `json:"originalFileName"`
	MimeType         string `json:"originalMimeType"`
	Type             string `json:"type"`
	Created          string `json:"fileCreatedAt"`
}

type ImmichSearchResponse struct {
	Assets struct {
		Items []ImmichFileResponse `json:"items"`
	} `json:"assets"`
}

func init() {
	RegisterIntegration("immich", func(baseURL string, s secretProvider.SecretService, logger *slog.Logger) (IntegrationService, error) {
		return NewImmichService(baseURL, s, logger)
	})
}

func NewImmichService(baseURL string, secretService secretProvider.SecretService, logger *slog.Logger) (*ImmichService, error) {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = strings.TrimSpace(os.Getenv("ONELAB_IMMICH_BASE_URL"))
	}
	if baseURL == "" {
		return nil, fmt.Errorf("required environment variable %q is not set", "ONELAB_IMMICH_BASE_URL")
	}
	apiKey, err := secretService.GetSecret("ONELAB_IMMICH_API_KEY")
	if err != nil {
		return nil, err
	}
	checkURL, _ := url.JoinPath(baseURL, "api/users/me")
	addUrl, _ := url.JoinPath(baseURL, "api/assets")
	getUrl, _ := url.JoinPath(baseURL, "api/assets")
	apiLookupUrl, _ := url.JoinPath(baseURL, "api/search/metadata")
	return &ImmichService{
		checkURL:     checkURL,
		addUrl:       addUrl,
		getUrl:       getUrl,
		apiLookupUrl: apiLookupUrl,
		apiKey:       apiKey,
		logger:       logger,
	}, nil
}

func (s *ImmichService) AddFile(ctx context.Context, file []byte, filename string) error {
	s.log(ctx, slog.LevelDebug, "immich upload started", "bytes", len(file))
	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)

	// Immich requires these fields, but prefers the capture date from the file's metadata.
	// The device fields are only required by older Immich versions.
	now := time.Now().UTC().Format(time.RFC3339)
	for key, value := range map[string]string{
		"deviceAssetId":  fmt.Sprintf("%s-%d", filename, len(file)),
		"deviceId":       "onelab-api",
		"fileCreatedAt":  now,
		"fileModifiedAt": now,
	} {
		if err := writer.WriteField(key, value); err != nil {
			return fmt.Errorf("failed to write multipart field: %v", err)
		}
	}

	// Create the form file field (Immich strictly requires the field name to be "assetData")
	part, err := writer.CreateFormFile("assetData", filename)
	if err != nil {
		return fmt.Errorf("failed to create multipart form file: %v", err)
	}
	if _, err := part.Write(file); err != nil {
		return fmt.Errorf("failed to copy file bytes to multipart: %v", err)
	}
	if err := writer.Close(); err != nil {
		return fmt.Errorf("failed to close multipart writer: %v", err)
	}

	req, err := http.NewRequestWithContext(ctx, "POST", s.addUrl, body)
	if err != nil {
		return fmt.Errorf("failed to create request: %v", err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("x-api-key", s.apiKey)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("failed to send request to immich: %v", err)
	}
	defer resp.Body.Close()

	// Immich returns 201 (Created) for new files or 200 (OK) for duplicates
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		s.log(ctx, slog.LevelWarn, "immich upload failed", "status", resp.StatusCode)
		bodyBytes, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("immich upload failed: status %d, response: %s", resp.StatusCode, string(bodyBytes))
	}

	s.log(ctx, slog.LevelInfo, "immich upload completed", "status", resp.StatusCode)
	return nil
}

func (s *ImmichService) GetFile(ctx context.Context, fileID string) ([]byte, error) {
	s.log(ctx, slog.LevelDebug, "immich download started")
	// Build the download URL: .../api/assets/{id}/original
	downloadPath, err := url.JoinPath(s.getUrl, fileID, "original")
	if err != nil {
		return nil, fmt.Errorf("failed to build download URL: %v", err)
	}
	req, err := http.NewRequestWithContext(ctx, "GET", downloadPath, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("x-api-key", s.apiKey)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to send download request to immich: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		s.log(ctx, slog.LevelWarn, "immich download failed", "status", resp.StatusCode)
		bodyBytes, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("immich download failed: status %d, response: %s", resp.StatusCode, string(bodyBytes))
	}

	fileData, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read immich file content: %v", err)
	}

	s.log(ctx, slog.LevelInfo, "immich download completed", "bytes", len(fileData), "status", resp.StatusCode)
	return fileData, nil
}

func (s *ImmichService) LookupFile(ctx context.Context, filename string) (any, error) {
	s.log(ctx, slog.LevelDebug, "immich lookup started")
	query, err := json.Marshal(map[string]string{"originalFileName": filename})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", s.apiLookupUrl, bytes.NewReader(query))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("x-api-key", s.apiKey)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		bodyBytes, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("request failed: received status code %d, response: %s", resp.StatusCode, string(bodyBytes))
	}
	var searchResp ImmichSearchResponse
	if err := json.NewDecoder(resp.Body).Decode(&searchResp); err != nil {
		return nil, fmt.Errorf("failed to decode immich lookup response: %v", err)
	}

	results := searchResp.Assets.Items
	s.log(ctx, slog.LevelInfo, "immich lookup completed", "result_count", len(results), "status", resp.StatusCode)
	return results, nil
}

func (s *ImmichService) CheckStatus(ctx context.Context) error {
	s.log(ctx, slog.LevelDebug, "immich health check started")
	req, err := http.NewRequestWithContext(ctx, "GET", s.checkURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("x-api-key", s.apiKey)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		s.log(ctx, slog.LevelWarn, "immich health check failed", "status", resp.StatusCode)
		return fmt.Errorf("immich health check failed with status: %d", resp.StatusCode)
	}

	s.log(ctx, slog.LevelDebug, "immich health check completed", "status", resp.StatusCode)
	return nil
}

func (s *ImmichService) log(ctx context.Context, level slog.Level, message string, args ...any) {
	if s.logger != nil {
		s.logger.Log(ctx, level, message, args...)
	}
}
