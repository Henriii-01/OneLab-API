package fileService

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/HTMLuke/OneLab-API/secretProvider"
)

// PaperlessService handles sending files to Paperless-ngx.
type PaperlessService struct {
	checkURL     string
	addUrl       string
	getUrl       string
	apiLookupUrl string
	token        string
	logger       *slog.Logger
}

type PaperlessFileMetadata struct {
	ID                  int     `json:"id"`
	Correspondent       int     `json:"correspondent"`
	DocumentType        int     `json:"document_type"`
	StoragePath         *int    `json:"storage_path"`
	Title               string  `json:"title"`
	Content             string  `json:"content"`
	Tags                []int   `json:"tags"`
	Created             string  `json:"created"`
	CreatedDate         string  `json:"created_date"`
	Modified            string  `json:"modified"`
	Added               string  `json:"added"`
	DeletedAt           *string `json:"deleted_at"`
	ArchiveSerialNumber *int    `json:"archive_serial_number"`
	OriginalFileName    string  `json:"original_file_name"`
	ArchivedFileName    string  `json:"archived_file_name"`
	Owner               int     `json:"owner"`
	UserCanChange       bool    `json:"user_can_change"`
	IsSharedByRequester bool    `json:"is_shared_by_requester"`
	Notes               []any   `json:"notes"`
	CustomFields        []any   `json:"custom_fields"`
	PageCount           int     `json:"page_count"`
	MimeType            string  `json:"mime_type"`
}

type PaperlessFileResponse struct {
	ID               int    `json:"id"`
	Title            string `json:"title"`
	OriginalFileName string `json:"original_file_name"`
	MimeType         string `json:"mime_type"`
	Created          string `json:"created"`
	PageCount        int    `json:"page_count"`
	Excerpt          string `json:"excerpt,omitempty"`
}

type PaperlessSearchResponse struct {
	Count    int                     `json:"count"`
	Next     *string                 `json:"next"`
	Previous *string                 `json:"previous"`
	All      []int                   `json:"all"`
	Results  []PaperlessFileMetadata `json:"results"`
}

func init() {
	RegisterIntegration("paperless", func(baseURL string, s secretProvider.SecretService, logger *slog.Logger) (IntegrationService, error) {
		return NewPaperlessService(baseURL, s, logger)
	})
}

func NewPaperlessService(baseURL string, secretService secretProvider.SecretService, logger *slog.Logger) (*PaperlessService, error) {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = strings.TrimSpace(os.Getenv("ONELAB_PAPERLESS_BASE_URL"))
	}
	if baseURL == "" {
		return nil, fmt.Errorf("required environment variable %q is not set", "ONELAB_PAPERLESS_BASE_URL")
	}
	token, err := secretService.GetSecret("ONELAB_PAPERLESS_TOKEN")
	if err != nil {
		return nil, err
	}
	checkURL, _ := url.JoinPath(baseURL, "api/documents/")
	addUrl, _ := url.JoinPath(baseURL, "api/documents/post_document/")
	getUrl, _ := url.JoinPath(baseURL, "api/documents/")
	apiLookupUrl, _ := url.JoinPath(baseURL, "api/documents/")
	return &PaperlessService{
		checkURL:     checkURL,
		addUrl:       addUrl,
		getUrl:       getUrl,
		token:        token,
		apiLookupUrl: apiLookupUrl,
		logger:       logger,
	}, nil
}

func (s *PaperlessService) AddFile(ctx context.Context, file []byte, filename string) error {
	return s.Upload(ctx, file, filename, "")
}

func (s *PaperlessService) Upload(ctx context.Context, file []byte, filename, title string) error {
	s.log(ctx, slog.LevelDebug, "paperless upload started", "bytes", len(file))
	// Initialize buffer and multipart writer
	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)

	// Create the form file field (Paperless strictly requires the field name to be "document")
	part, err := writer.CreateFormFile("document", filename)
	if err != nil {
		return fmt.Errorf("failed to create multipart form file: %v", err)
	}

	// Stream the []byte into the multipart field
	_, err = io.Copy(part, bytes.NewReader(file))
	if err != nil {
		return fmt.Errorf("failed to copy file bytes to multipart: %v", err)
	}

	if title != "" {
		if err := writer.WriteField("title", title); err != nil {
			return fmt.Errorf("failed to write title: %v", err)
		}
	}

	// CRITICAL: Close the writer BEFORE creating the request.
	// This appends the final multipart boundary to the buffer.
	if err := writer.Close(); err != nil {
		return fmt.Errorf("failed to close multipart writer: %v", err)
	}

	_, _, err = s.call(ctx, http.MethodPost, s.addUrl, writer.FormDataContentType(), body)
	return err
}

func (s *PaperlessService) GetFile(ctx context.Context, fileID string) ([]byte, error) {
	fileData, _, err := s.GetFileWithName(ctx, fileID)
	return fileData, err
}

func (s *PaperlessService) GetFileWithName(ctx context.Context, fileID string) ([]byte, string, error) {
	file, header, err := s.call(ctx, http.MethodGet, s.getUrl+fileID+"/download/", "", nil)
	if err != nil {
		return nil, "", err
	}
	filename, err := filenameFromContentDisposition(header.Get("Content-Disposition"))
	return file, filename, err
}

func filenameFromContentDisposition(value string) (string, error) {
	if value == "" {
		return "", fmt.Errorf("paperless download response does not contain a Content-Disposition header")
	}
	_, params, err := mime.ParseMediaType(value)
	if err != nil {
		return "", fmt.Errorf("failed to parse paperless Content-Disposition header: %w", err)
	}
	filename, ok := params["filename"]
	if !ok || filename == "" {
		return "", fmt.Errorf("paperless Content-Disposition header does not contain a filename")
	}
	return filename, nil
}

func (s *PaperlessService) LookupFile(ctx context.Context, filename string) (any, error) {
	return s.search(ctx, url.Values{"title__icontains": {filename}})
}

func (s *PaperlessService) SearchFiles(ctx context.Context, query string, limit int) (any, error) {
	return s.search(ctx, url.Values{"query": {query}, "page_size": {strconv.Itoa(limit)}})
}

func (s *PaperlessService) search(ctx context.Context, params url.Values) (any, error) {
	params.Set("truncate_content", "true")
	var found PaperlessSearchResponse
	if err := s.getJSON(ctx, s.apiLookupUrl+"?"+params.Encode(), &found); err != nil {
		return nil, err
	}
	results := []PaperlessFileResponse{}
	for _, d := range found.Results {
		excerpt := []rune(strings.Join(strings.Fields(d.Content), " "))
		results = append(results, PaperlessFileResponse{
			ID: d.ID, Title: d.Title, OriginalFileName: d.OriginalFileName, MimeType: d.MimeType,
			Created: d.Created, PageCount: d.PageCount, Excerpt: string(excerpt[:min(len(excerpt), 300)]),
		})
	}
	return results, nil
}

func (s *PaperlessService) CheckStatus(ctx context.Context) error {
	s.log(ctx, slog.LevelDebug, "paperless health check started")
	req, err := http.NewRequestWithContext(ctx, "GET", s.checkURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", fmt.Sprintf("Token %s", s.token))

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		s.log(ctx, slog.LevelWarn, "paperless health check failed", "status", resp.StatusCode)
		return fmt.Errorf("paperless authentication failed with status: %d", resp.StatusCode)
	}

	s.log(ctx, slog.LevelDebug, "paperless health check completed", "status", resp.StatusCode)
	return nil
}

func (s *PaperlessService) log(ctx context.Context, level slog.Level, message string, args ...any) {
	if s.logger != nil {
		s.logger.Log(ctx, level, message, args...)
	}
}

func (s *PaperlessService) GetText(ctx context.Context, fileID string) ([]byte, error) {
	var document PaperlessFileMetadata
	err := s.getJSON(ctx, s.apiLookupUrl+fileID+"/", &document)
	return []byte(document.Content), err
}

func (s *PaperlessService) getJSON(ctx context.Context, requestURL string, into any) error {
	body, _, err := s.call(ctx, http.MethodGet, requestURL, "", nil)
	if err != nil {
		return err
	}
	return json.Unmarshal(body, into)
}

func (s *PaperlessService) call(ctx context.Context, method, requestURL, contentType string, body io.Reader) ([]byte, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, method, requestURL, body)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Authorization", "Token "+s.token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	data, header, err := send(req)
	if err != nil {
		s.log(ctx, slog.LevelWarn, "paperless request failed", "method", method, "error", err)
		return nil, nil, fmt.Errorf("paperless request failed: %w", err)
	}
	s.log(ctx, slog.LevelInfo, "paperless request completed", "method", method, "bytes", len(data))
	return data, header, nil
}
