package fileService

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type testSecrets map[string]string

func (s testSecrets) GetSecret(key string) (string, error) {
	if s[key] == "" {
		return "", io.EOF
	}
	return s[key], nil
}

func newTestImmich(t *testing.T, items string) (*ImmichService, *string) {
	t.Helper()
	var uploaded string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/users/me", func(w http.ResponseWriter, r *http.Request) {})
	mux.HandleFunc("POST /api/search/metadata", func(w http.ResponseWriter, r *http.Request) {
		var query map[string]string
		if err := json.NewDecoder(r.Body).Decode(&query); err != nil || query["originalFileName"] == "" {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		io.WriteString(w, `{"assets":{"items":`+items+`}}`)
	})
	mux.HandleFunc("GET /api/assets/abc", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"id":"abc","originalFileName":"IMG_1.jpg"}`)
	})
	mux.HandleFunc("GET /api/assets/abc/original", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "image")
	})
	mux.HandleFunc("POST /api/assets", func(w http.ResponseWriter, r *http.Request) {
		file, header, err := r.FormFile("assetData")
		if err != nil || r.FormValue("fileCreatedAt") == "" || r.FormValue("fileModifiedAt") == "" {
			http.Error(w, "bad upload", http.StatusBadRequest)
			return
		}
		data, _ := io.ReadAll(file)
		uploaded = header.Filename + ":" + string(data)
		w.WriteHeader(http.StatusCreated)
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)

	service, err := NewImmichService(server.URL, testSecrets{"ONELAB_IMMICH_API_KEY": "key"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return service, &uploaded
}

func TestImmichTransferUsesOriginalFilename(t *testing.T) {
	service, uploaded := newTestImmich(t, `[{"id":"abc","originalFileName":"IMG_1.jpg"}]`)
	// Immich acts as both source and target, covering lookup, download and upload.
	err, status := NewFileController(nil, nil).TransferHandler(service, service, "IMG_1", "", context.Background())
	if err != nil || status != http.StatusOK {
		t.Fatalf("transfer failed: status %d, %v", status, err)
	}
	if *uploaded != "IMG_1.jpg:image" {
		t.Fatalf("unexpected upload %q", *uploaded)
	}
}

func TestImmichTransferRequiresExactlyOneMatch(t *testing.T) {
	for items, want := range map[string]int{
		`[]`:                        http.StatusNotFound,
		`[{"id":"abc"},{"id":"d"}]`: http.StatusBadRequest,
	} {
		service, _ := newTestImmich(t, items)
		err, status := NewFileController(nil, nil).TransferHandler(service, service, "IMG", "", context.Background())
		if err == nil || status != want {
			t.Errorf("items %s: got status %d, %v; want %d", items, status, err, want)
		}
	}
}

func TestImmichStatusAndConfiguration(t *testing.T) {
	service, _ := newTestImmich(t, `[]`)
	if err := service.CheckStatus(context.Background()); err != nil {
		t.Fatal(err)
	}
	service.apiKey = "wrong"
	if err := service.CheckStatus(context.Background()); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("expected a 401 error, got %v", err)
	}
	if _, err := NewImmichService("", testSecrets{"ONELAB_IMMICH_API_KEY": "key"}, nil); err == nil {
		t.Error("expected an error without a base URL")
	}
	if _, err := NewImmichService("http://immich", testSecrets{}, nil); err == nil {
		t.Error("expected an error without an API key")
	}
}
