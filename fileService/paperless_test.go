package fileService

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPaperlessLookupAcceptsNumericMetadata(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"count":1,"results":[{"id":7,"title":"report","original_file_name":"report.pdf","storage_path":2,"archive_serial_number":42}]}`)
	}))
	defer server.Close()

	service, err := NewPaperlessService(server.URL, testSecrets{"ONELAB_PAPERLESS_TOKEN": "token"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.LookupFile(context.Background(), "report")
	if err != nil {
		t.Fatal(err)
	}
	files := result.([]PaperlessFileResponse)
	if len(files) != 1 || files[0].ID != 7 || files[0].OriginalFileName != "report.pdf" {
		t.Fatalf("unexpected result %+v", files)
	}
}
