package fileService

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const maxUploadBytes = 200 << 20

// IDs end up in service URLs, so no slashes or dots
var validID = regexp.MustCompile(`^[0-9a-fA-F-]+$`).MatchString

type FileController struct {
	// A map of available integration services (e.g., "nextcloud", "paperless")
	integrations map[string]IntegrationService
	encryption   func(method string, file []byte) ([]byte, error)
	logger       *slog.Logger
}

func NewFileController(logger *slog.Logger, encryption func(method string, file []byte) ([]byte, error)) *FileController {
	return &FileController{
		integrations: make(map[string]IntegrationService),
		encryption:   encryption,
		logger:       logger,
	}
}

// AddIntegration allows registering more services dynamically
func (c *FileController) AddIntegration(name string, service IntegrationService) {
	c.integrations[name] = service
}

func (c *FileController) HTTPTransferHandler(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	var body struct{ Source, Target, ID, Filename, Encryption string }
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, fmt.Sprintf("invalid request body: %v", err), http.StatusBadRequest)
		return
	}
	svc, tvc := c.integrations[body.Source], c.integrations[body.Target]
	if svc == nil || tvc == nil {
		http.Error(w, "source and target must be supported integrations", http.StatusBadRequest)
		return
	}
	if (body.ID == "" && body.Filename == "") || (body.ID != "" && !validID(body.ID)) {
		http.Error(w, "filename or a valid id is required", http.StatusBadRequest)
		return
	}

	var err error
	var statusCode int
	if body.ID != "" {
		err, statusCode = c.copyFile(r.Context(), svc, tvc, body.ID, body.ID, body.Encryption)
	} else {
		err, statusCode = c.TransferHandler(svc, tvc, body.Filename, body.Encryption, r.Context())
	}
	level, message := slog.LevelInfo, "file transfer completed"
	if err != nil {
		level, message = slog.LevelWarn, "file transfer failed"
		http.Error(w, fmt.Sprintf("Error transferring file: %v", err), statusCode)
	}
	c.log(r.Context(), level, message, "source", body.Source, "target", body.Target, "status", statusCode, "duration_ms", time.Since(started).Milliseconds())
}

func (c *FileController) TransferHandler(svc IntegrationService, tvc IntegrationService, filename, encryption string, ctx context.Context) (error, int) {
	foundFiles, err, statusCode := c.LookupHandler(svc, filename, ctx) // Reuse the lookup handler to validate the file exists before transfer
	if err != nil {
		return err, statusCode
	}

	var ids, names []string
	switch files := foundFiles.(type) {
	case []NextcloudFileResponse:
		for _, f := range files {
			ids, names = append(ids, f.Path), append(names, "")
		}
	case []PaperlessFileResponse:
		for _, f := range files {
			ids, names = append(ids, strconv.Itoa(f.ID)), append(names, f.OriginalFileName)
		}
	case []ImmichFileResponse:
		for _, f := range files {
			ids, names = append(ids, f.ID), append(names, f.OriginalFileName)
		}
	default:
		return fmt.Errorf("unsupported response type from source lookup"), http.StatusInternalServerError
	}
	if len(ids) == 0 {
		return fmt.Errorf("file '%s' not found in source", filename), http.StatusNotFound
	}
	if len(ids) > 1 {
		return fmt.Errorf("multiple files found with name '%s' in source, please specify more precise filename", filename), http.StatusBadRequest
	}
	if names[0] != "" {
		filename = names[0]
	}
	return c.copyFile(ctx, svc, tvc, ids[0], filename, encryption)
}

func (c *FileController) copyFile(ctx context.Context, svc, tvc IntegrationService, fileID, filename, encryption string) (error, int) {
	var file []byte
	var err error
	if named, ok := svc.(NamedFileGetter); ok {
		file, filename, err = named.GetFileWithName(ctx, fileID)
	} else {
		file, err = svc.GetFile(ctx, fileID)
	}
	if err != nil {
		return fmt.Errorf("error retrieving file content: %w", err), statusOf(err)
	}
	if encryption != "" {
		if c.encryption == nil {
			return fmt.Errorf("encryption provider is not configured"), http.StatusNotImplemented
		}
		file, err = c.encryption(encryption, file)
		if err != nil {
			return fmt.Errorf("error encrypting file with %s: %v", encryption, err), http.StatusBadRequest
		}
		// add right extension to filename if encrypted
		filename += ".pgp"
	}

	if err := tvc.AddFile(ctx, file, filename); err != nil {
		return fmt.Errorf("error adding file to target: %v", err), http.StatusInternalServerError
	}
	return nil, http.StatusOK
}

// CheckIntegrationsStatus verifies the connectivity of all registered integrations.
func (c *FileController) CheckIntegrationsStatus(ctx context.Context) map[string]string {
	statusMap := make(map[string]string)
	for name, svc := range c.integrations {
		if err := svc.CheckStatus(ctx); err != nil {
			c.log(ctx, slog.LevelWarn, "integration health check failed", "integration", name)
			statusMap[name] = fmt.Sprintf("DOWN (%v)", err.Error())
		} else {
			c.log(ctx, slog.LevelDebug, "integration health check passed", "integration", name)
			statusMap[name] = "OK"
		}
	}
	return statusMap
}

func (c *FileController) HTTPLookupHandler(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	source, filename := strings.ToLower(r.URL.Query().Get("source")), r.URL.Query().Get("filename")
	svc, exists := c.integrations[source]
	if !exists || filename == "" {
		http.Error(w, "a supported source and a filename are required", http.StatusBadRequest)
		return
	}
	result, err, statusCode := c.LookupHandler(svc, filename, r.Context())
	if err != nil {
		c.log(r.Context(), slog.LevelWarn, "file lookup failed", "source", source, "status", statusCode, "duration_ms", time.Since(started).Milliseconds())
		http.Error(w, fmt.Sprintf("Error looking up file from %s: %v", source, err), statusCode)
		return
	}
	c.log(r.Context(), slog.LevelInfo, "file lookup completed", "source", source, "status", statusCode, "duration_ms", time.Since(started).Milliseconds())
	c.reply(w, r, result, nil)
}

func (c *FileController) LookupHandler(svc IntegrationService, filename string, ctx context.Context) (any, error, int) {
	lookuper, ok := svc.(FileLookuper)
	if !ok {
		return nil, fmt.Errorf("lookup not supported for source"), http.StatusBadRequest
	}
	result, err := lookuper.LookupFile(ctx, filename)
	if err != nil {
		return nil, err, http.StatusInternalServerError
	}
	return result, nil, http.StatusOK
}

// HTTPSearchHandler searches by content (query) or by person
func (c *FileController) HTTPSearchHandler(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	svc, query, person := c.integrations[q.Get("source")], q.Get("query"), q.Get("person")
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit < 1 {
		limit = 25
	}
	limit = min(limit, 100)

	var result any
	var err error
	if searcher, ok := svc.(FileSearcher); ok && query != "" {
		result, err = searcher.SearchFiles(r.Context(), query, limit)
	} else if searcher, ok := svc.(PersonSearcher); ok && person != "" {
		result, err = searcher.SearchPerson(r.Context(), person, limit)
	} else {
		http.Error(w, "source does not support this search", http.StatusBadRequest)
		return
	}
	c.reply(w, r, result, err)
}

// HTTPContentHandler downloads a file, format=text returns only its text
func (c *FileController) HTTPContentHandler(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	svc, ok := c.integrations[q.Get("source")]
	if !ok || !validID(q.Get("id")) {
		http.Error(w, "a supported source and a valid id are required", http.StatusBadRequest)
		return
	}
	get := svc.GetFile
	if q.Get("format") == "text" {
		texts, ok := svc.(TextGetter)
		if !ok {
			http.Error(w, "source does not provide text", http.StatusBadRequest)
			return
		}
		get = texts.GetText
	}
	file, err := get(r.Context(), q.Get("id"))
	c.reply(w, r, file, err)
}

func (c *FileController) HTTPUploadHandler(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)
	part, header, err := r.FormFile("file")
	if err != nil {
		status := http.StatusBadRequest
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		http.Error(w, "a multipart field 'file' of at most 200 MiB is required", status)
		return
	}
	defer r.MultipartForm.RemoveAll()
	defer part.Close()
	svc, ok := c.integrations[r.FormValue("target")].(Uploader)
	if !ok {
		http.Error(w, "a target that accepts uploads is required", http.StatusBadRequest)
		return
	}
	file, err := io.ReadAll(part)
	if err == nil {
		err = svc.Upload(r.Context(), file, header.Filename, r.FormValue("title"))
	}
	c.reply(w, r, map[string]any{"filename": header.Filename, "size": len(file)}, err)
}

func statusOf(err error) int {
	if errors.Is(err, ErrNotFound) {
		return http.StatusNotFound
	}
	if errors.Is(err, ErrAmbiguous) {
		return http.StatusBadRequest
	}
	return http.StatusInternalServerError
}

func (c *FileController) reply(w http.ResponseWriter, r *http.Request, result any, err error) {
	if err != nil {
		status := statusOf(err)
		c.log(r.Context(), slog.LevelWarn, "file request failed", "path", r.URL.Path, "status", status, "error", err)
		http.Error(w, http.StatusText(status), status)
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if file, ok := result.([]byte); ok {
		w.Header().Set("Content-Type", http.DetectContentType(file))
		_, _ = w.Write(file)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}

func (c *FileController) log(ctx context.Context, level slog.Level, message string, args ...any) {
	if c.logger != nil {
		c.logger.Log(ctx, level, message, args...)
	}
}

func (c *FileController) RegisterRoutes(mux *http.ServeMux, authMiddleware func(http.Handler) http.Handler) {
	for route, handler := range map[string]http.HandlerFunc{
		"POST /api/v1/files/transfer/": c.HTTPTransferHandler,
		"GET /api/v1/files/lookup/":    c.HTTPLookupHandler,
		"GET /api/v1/files/search":     c.HTTPSearchHandler,
		"GET /api/v1/files/content":    c.HTTPContentHandler,
		"POST /api/v1/files/upload":    c.HTTPUploadHandler,
	} {
		mux.Handle(route, authMiddleware(handler))
	}
}
