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

	_, err = s.call(ctx, http.MethodPost, s.addUrl, writer.FormDataContentType(), body)
	return err
}

func (s *ImmichService) GetFile(ctx context.Context, fileID string) ([]byte, error) {
	return s.call(ctx, http.MethodGet, s.getUrl+"/"+fileID+"/original", "", nil)
}

func (s *ImmichService) LookupFile(ctx context.Context, filename string) (any, error) {
	return s.search(ctx, "metadata", map[string]any{"originalFileName": filename})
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

func (s *ImmichService) SearchFiles(ctx context.Context, query string, limit int) (any, error) {
	return s.search(ctx, "smart", map[string]any{"query": query, "size": limit})
}

func (s *ImmichService) SearchPerson(ctx context.Context, name string, limit int) (any, error) {
	id, err := s.findPerson(ctx, name)
	if err != nil || id == "" {
		return []ImmichFileResponse{}, err
	}
	return s.search(ctx, "metadata", map[string]any{"personIds": []string{id}, "size": limit})
}

func (s *ImmichService) search(ctx context.Context, kind string, query map[string]any) (any, error) {
	found := ImmichSearchResponse{}
	found.Assets.Items = []ImmichFileResponse{} // [] instead of null
	err := s.callJSON(ctx, http.MethodPost, strings.TrimSuffix(s.apiLookupUrl, "metadata")+kind, query, &found)
	return found.Assets.Items, err
}

// findPerson returns "" if nobody matches
func (s *ImmichService) findPerson(ctx context.Context, name string) (string, error) {
	var people []struct{ ID, Name string }
	searchURL := strings.TrimSuffix(s.apiLookupUrl, "metadata") + "person?" + url.Values{"name": {name}}.Encode()
	if err := s.callJSON(ctx, http.MethodGet, searchURL, nil, &people); err != nil || len(people) == 0 {
		return "", err
	}
	var exact []string
	for _, p := range people {
		if strings.EqualFold(p.Name, name) {
			exact = append(exact, p.ID)
		}
	}
	if len(exact) == 1 {
		return exact[0], nil
	}
	if len(people) == 1 {
		return people[0].ID, nil
	}
	return "", fmt.Errorf("person %q: %w", name, ErrAmbiguous)
}

func (s *ImmichService) GetFileWithName(ctx context.Context, fileID string) ([]byte, string, error) {
	var asset ImmichFileResponse
	if err := s.callJSON(ctx, http.MethodGet, s.getUrl+"/"+fileID, nil, &asset); err != nil {
		return nil, "", fmt.Errorf("immich asset request failed: %w", err)
	}
	file, err := s.GetFile(ctx, fileID)
	return file, asset.OriginalFileName, err
}

func (s *ImmichService) callJSON(ctx context.Context, method, requestURL string, body, into any) error {
	var payload bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&payload).Encode(body); err != nil {
			return err
		}
	}
	data, err := s.call(ctx, method, requestURL, "application/json", &payload)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, into)
}

func (s *ImmichService) call(ctx context.Context, method, requestURL, contentType string, body io.Reader) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, requestURL, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("x-api-key", s.apiKey)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	data, _, err := send(req)
	if err != nil {
		s.log(ctx, slog.LevelWarn, "immich request failed", "method", method, "error", err)
		return nil, fmt.Errorf("immich request failed: %w", err)
	}
	s.log(ctx, slog.LevelInfo, "immich request completed", "method", method, "bytes", len(data))
	return data, nil
}
