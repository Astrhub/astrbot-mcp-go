package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Astrhub/astrbot-mcp-go/internal/auth"
)

func TestUploadFileReplaysMultipartAfterRefresh(t *testing.T) {
	path := filepath.Join(t.TempDir(), "示例.png")
	if err := os.WriteFile(path, []byte("payload"), 0600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		file, header, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
			return
		}
		defer file.Close()
		data, err := io.ReadAll(file)
		if err != nil || string(data) != "payload" || r.ContentLength <= header.Size {
			t.Errorf("incomplete multipart request: data=%q, size=%d, err=%v", data, r.ContentLength, err)
		}
		if header.Filename != "示例.png" || header.Header.Get("Content-Type") != "image/png" {
			t.Errorf("unexpected file metadata: %+v", header)
		}
		switch r.Header.Get("Authorization") {
		case "Bearer token1":
			w.WriteHeader(http.StatusUnauthorized)
		case "Bearer token2":
			fmt.Fprint(w, `{"status":"ok","data":{"attachment_id":"new"}}`)
		default:
			t.Error("unexpected authorization header")
		}
	}))
	defer srv.Close()

	manager := auth.NewManager(srv.Client())
	var tokens int
	err := manager.ConfigureHosted(srv.URL, func(context.Context) (string, string, error) {
		tokens++
		return fmt.Sprintf("token%d", tokens), "test-user", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	api := New(srv.URL, time.Second, manager)
	out, err := api.UploadFile(t.Context(), http.MethodPost, "/api/v1/file", nil, FileUpload{Path: path})
	if err != nil || tokens != 2 || out.(map[string]any)["attachment_id"] != "new" {
		t.Fatalf("unexpected result: tokens=%d, out=%v, err=%v", tokens, out, err)
	}
}

func TestUploadFileSniffsUnknownTypeAndReturnsAPIError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sample")
	if err := os.WriteFile(path, []byte("GIF89a"), 0600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		file, header, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
			return
		}
		defer file.Close()
		if header.Header.Get("Content-Type") != "image/gif" || header.Size != 6 {
			t.Errorf("unexpected type or size after sniffing: %+v", header)
		}
		fmt.Fprint(w, `{"status":"error","message":"rejected"}`)
	}))
	defer srv.Close()
	api := New(srv.URL, time.Second, nil)
	_, err := api.UploadFile(t.Context(), http.MethodPost, "/api/v1/file", nil, FileUpload{Path: path})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Message != "rejected" || apiErr.Path != "/api/v1/file" {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestUploadFileRejectsInvalidParts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	api := New("", time.Second, nil)
	for _, tc := range []struct {
		upload FileUpload
		want   string
	}{
		{FileUpload{Path: dir}, "regular file"},
		{FileUpload{Path: path, FieldName: "file\r\nheader"}, "line breaks"},
		{FileUpload{Path: path, Fields: map[string]string{"x\n": "y"}}, "invalid"},
		{FileUpload{Path: path, Fields: map[string]string{"file": "text"}}, "duplicate"},
	} {
		_, err := api.UploadFile(t.Context(), http.MethodPost, "/api/v1/file", nil, tc.upload)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("upload %+v: expected %q, got %v", tc.upload, tc.want, err)
		}
	}
}
