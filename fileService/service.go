package fileService

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
)

var (
	ErrNotFound  = errors.New("not found")
	ErrAmbiguous = errors.New("several matches")
)

// IntegrationService is the base interface.
// Every registered integration MUST at least support checking its connectivity status.
type IntegrationService interface {
	CheckStatus(ctx context.Context) error
	GetFile(ctx context.Context, fileID string) ([]byte, error)
	AddFile(ctx context.Context, file []byte, filename string) error
}

// NamedFileGetter is an optional interface for integrations that can return
// the filename supplied by the source while downloading a file.
type NamedFileGetter interface {
	GetFileWithName(ctx context.Context, fileID string) ([]byte, string, error)
}

// FileTransferer is an optional interface.
// Only implemented by services that support uploading/transferring files.
type FileTransferer interface {
	TransferFile(ctx context.Context, file multipart.File, header *multipart.FileHeader) error
}

// FileLookuper is an optional interface.
// Only implemented by services that support searching/looking up files.
type FileLookuper interface {
	LookupFile(ctx context.Context, filename string) (any, error)
}

// FileSearcher is an optional interface for services that search file contents.
type FileSearcher interface {
	SearchFiles(ctx context.Context, query string, limit int) (any, error)
}

// PersonSearcher is an optional interface for services that recognize people.
type PersonSearcher interface {
	SearchPerson(ctx context.Context, name string, limit int) (any, error)
}

// TextGetter is an optional interface for services that know the text of a file.
type TextGetter interface {
	GetText(ctx context.Context, fileID string) ([]byte, error)
}

// Uploader is an optional interface for uploads with a title, which may be empty.
type Uploader interface {
	Upload(ctx context.Context, file []byte, filename, title string) error
}

func send(req *http.Request) ([]byte, http.Header, error) {
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil, ErrNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, nil, fmt.Errorf("status %d, response: %s", resp.StatusCode, body)
	}
	return body, resp.Header, err
}
