package fileService

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type transferTestService struct {
	uploadedFilename string
	uploadedFile     []byte
	originalFilename string
}

func (s *transferTestService) CheckStatus(context.Context) error {
	return nil
}

func (s *transferTestService) GetFile(context.Context, string) ([]byte, error) {
	return []byte("source file"), nil
}

func (s *transferTestService) AddFile(_ context.Context, file []byte, filename string) error {
	s.uploadedFile = file
	s.uploadedFilename = filename
	return nil
}

func (s *transferTestService) LookupFile(context.Context, string) (any, error) {
	return []PaperlessFileResponse{{ID: 1, OriginalFileName: s.originalFilename}}, nil
}

func TestTransferHandlerAddsArmoredExtensionWhenEncrypted(t *testing.T) {
	source := &transferTestService{originalFilename: "report.pdf"}
	target := &transferTestService{}
	controller := NewFileController(nil, func(_ string, file []byte) ([]byte, error) {
		return append([]byte("-----BEGIN PGP MESSAGE-----\n"), file...), nil
	})

	err, status := controller.TransferHandler(source, target, "report.pdf", "pgp", context.Background())
	if err != nil {
		t.Fatalf("expected transfer to succeed, got %v", err)
	}
	if status != 200 {
		t.Fatalf("expected status 200, got %d", status)
	}
	if target.uploadedFilename != "report.pdf.pgp" {
		t.Fatalf("expected encrypted filename report.pdf.pgp, got %q", target.uploadedFilename)
	}
	if len(target.uploadedFile) == 0 {
		t.Fatal("expected encrypted file contents to be uploaded")
	}
}

func TestTransferHandlerKeepsFilenameWhenUnencrypted(t *testing.T) {
	source := &transferTestService{originalFilename: "report.pdf"}
	target := &transferTestService{}
	controller := NewFileController(nil, nil)

	err, status := controller.TransferHandler(source, target, "report.pdf", "", context.Background())
	if err != nil {
		t.Fatalf("expected transfer to succeed, got %v", err)
	}
	if status != 200 {
		t.Fatalf("expected status 200, got %d", status)
	}
	if target.uploadedFilename != "report.pdf" {
		t.Fatalf("expected filename report.pdf, got %q", target.uploadedFilename)
	}
}

func TestTransferHandlerUsesPaperlessOriginalFilename(t *testing.T) {
	source := &transferTestService{originalFilename: "invoice.pdf"}
	target := &transferTestService{}
	controller := NewFileController(nil, nil)

	err, status := controller.TransferHandler(source, target, "user-provided-name", "", context.Background())
	if err != nil {
		t.Fatalf("expected transfer to succeed, got %v", err)
	}
	if status != 200 {
		t.Fatalf("expected status 200, got %d", status)
	}
	if target.uploadedFilename != "invoice.pdf" {
		t.Fatalf("expected filename invoice.pdf, got %q", target.uploadedFilename)
	}
}

func TestFileEndpoints(t *testing.T) {
	stored := map[string]string{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case r.URL.Path == "/api/documents/" && r.URL.Query().Get("query") == "lease":
			io.WriteString(w, `{"results":[{"id":7,"title":"Lease","content":"some  text"}]}`)
		case r.URL.Path == "/api/documents/":
			io.WriteString(w, `{"results":[]}`)
		case r.URL.Path == "/api/documents/7/":
			io.WriteString(w, `{"id":7,"content":"full text"}`)
		case r.URL.Path == "/api/documents/post_document/":
			stored["paperless"] = string(body)
		case r.URL.Path == "/api/search/person":
			io.WriteString(w, `[{"id":"p1","name":"Mia"},{"id":"p2","name":"Miami"}]`)
		case r.URL.Path == "/api/search/metadata" && strings.Contains(string(body), `"p1"`), r.URL.Path == "/api/search/smart":
			io.WriteString(w, `{"assets":{"items":[{"id":"ab","originalFileName":"a.jpg"}]}}`)
		case r.URL.Path == "/api/assets/ab":
			io.WriteString(w, `{"id":"ab","originalFileName":"a.jpg"}`)
		case r.URL.Path == "/api/assets/ab/original":
			io.WriteString(w, "image")
		case r.URL.Path == "/api/documents/7/download/":
			w.Header().Set("Content-Disposition", `attachment; filename="lease.pdf"`)
			io.WriteString(w, "%PDF-")
		default:
			http.Error(w, "secret upstream detail", http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	secrets := testSecrets{"ONELAB_PAPERLESS_TOKEN": "t", "ONELAB_IMMICH_API_KEY": "k"}
	controller := NewFileController(nil, nil)
	for _, name := range []string{"paperless", "immich"} {
		service, err := Builders()[name](upstream.URL, secrets, nil)
		if err != nil {
			t.Fatal(err)
		}
		controller.AddIntegration(name, service)
	}
	mux := http.NewServeMux()
	controller.RegisterRoutes(mux, func(next http.Handler) http.Handler { return next })
	check := func(r *http.Request, status int, want string) {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != status || !strings.Contains(w.Body.String(), want) || strings.Contains(w.Body.String(), "secret") {
			t.Errorf("%s %s: got %d %s; want %d %s", r.Method, r.URL, w.Code, w.Body, status, want)
		}
	}

	for _, test := range []struct {
		url    string
		status int
		want   string
	}{
		{"search?source=paperless&query=lease", 200, `"excerpt":"some text"`},
		{"search?source=paperless&query=none", 200, `[]`},
		{"search?source=paperless&person=Mia", 400, ""},
		{"search?source=immich&query=beach", 200, `"originalFileName":"a.jpg"`},
		{"search?source=immich&person=mia", 200, `"originalFileName":"a.jpg"`},
		{"search?source=immich&person=Mi", 400, ""},
		{"search?source=paperless&query=none&limit=101", 200, `[]`},
		{"content?source=paperless&id=7&format=text", 200, "full text"},
		{"content?source=paperless&id=8&format=text", 404, ""},
		{"content?source=paperless&id=../users&format=text", 400, ""},
		{"content?source=paperless&id=7", 200, "%PDF-"},
		{"content?source=immich&id=ab", 200, "image"},
		{"content?source=immich&id=ab&format=text", 400, ""},
		{"search?source=unknown&query=x", 400, ""},
	} {
		check(httptest.NewRequest("GET", "/api/v1/files/"+test.url, nil), test.status, test.want)
	}

	upload := func(fields map[string]string, status int) {
		t.Helper()
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		for key, value := range fields {
			form.WriteField(key, value)
		}
		part, _ := form.CreateFormFile("file", "new.txt")
		io.WriteString(part, "data")
		form.Close()
		r := httptest.NewRequest("POST", "/api/v1/files/upload", &body)
		r.Header.Set("Content-Type", form.FormDataContentType())
		check(r, status, "")
	}
	upload(map[string]string{"target": "paperless", "title": "My title"}, 200)
	upload(map[string]string{"target": "unknown"}, 400)
	if !strings.Contains(stored["paperless"], "My title") || !strings.Contains(stored["paperless"], "data") {
		t.Errorf("unexpected uploads: %q", stored)
	}

	transfer := func(body string, status int) {
		t.Helper()
		check(httptest.NewRequest("POST", "/api/v1/files/transfer/", strings.NewReader(body)), status, "")
	}
	transfer(`{"source":"immich","target":"paperless","id":"ab"}`, 200)
	transfer(`{"source":"immich","target":"paperless","id":"../ab"}`, 400)
	if !strings.Contains(stored["paperless"], `filename="a.jpg"`) {
		t.Errorf("photo was not copied under its name: %q", stored)
	}
}
