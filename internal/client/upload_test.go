package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Astrhub/astrbot-mcp-go/internal/auth"
)

func TestUploadRedirects(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plugin.zip")
	if err := os.WriteFile(path, []byte("plugin"), 0600); err != nil {
		t.Fatal(err)
	}
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("upload left the original server")
	}))
	defer other.Close()

	for _, tc := range []struct {
		code     int
		location string
		follow   bool
	}{
		{307, "/destination", true},
		{308, "/destination", true},
		{307, other.URL, false},
		{308, "", false},
		{302, "/destination", false},
	} {
		t.Run(fmt.Sprint(tc.code), func(t *testing.T) {
			var original []byte
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				if r.URL.Path == "/upload" {
					original = body
					w.Header().Set("Location", tc.location)
					w.WriteHeader(tc.code)
					return
				}
				if !tc.follow || r.Method != http.MethodPost || !bytes.Equal(original, body) || !bytes.Contains(body, []byte("plugin.zip")) {
					t.Errorf("unexpected replay: %s %s, body size %d", r.Method, r.URL, len(body))
				}
				fmt.Fprint(w, `{"status":"ok","data":"installed"}`)
			}))
			defer srv.Close()
			api := New(srv.URL, time.Second, nil)
			out, err := api.UploadFile(t.Context(), http.MethodPost, "/upload", nil, FileUpload{Path: path})
			if tc.follow {
				if err != nil || out != "installed" {
					t.Fatalf("upload failed: %v, %v", out, err)
				}
				return
			}
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.StatusCode != tc.code {
				t.Fatalf("expected redirect error, got %v, %v", out, err)
			}
		})
	}
}

func TestUploadCancellationStopsSnapshot(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	source := strings.NewReader("firstsecond")
	reader := uploadReader{ctx: ctx, source: source}
	var buf [5]byte
	if _, err := io.ReadFull(reader, buf[:]); err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := io.Copy(io.Discard, reader); !errors.Is(err, context.Canceled) || source.Len() != len("second") {
		t.Fatalf("read past cancellation: remaining=%d err=%v", source.Len(), err)
	}
	api := New("", time.Second, nil)
	if _, err := api.UploadFile(ctx, http.MethodPost, "/api/v1/file", nil, FileUpload{Path: "missing"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation before opening the file, got %v", err)
	}
}

func TestUploadRemovedSnapshotPreservesSuccess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows cannot unlink the open snapshot")
	}
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	path := filepath.Join(tmp, "note.txt")
	if err := os.WriteFile(path, []byte("notes"), 0600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Error(err)
			return
		}
		files, err := filepath.Glob(filepath.Join(tmp, "astrbot-mcp-upload-*"))
		if err != nil || len(files) != 1 {
			t.Errorf("expected one snapshot: %v, %v", files, err)
			return
		}
		if err := os.Remove(files[0]); err != nil {
			t.Error(err)
		}
		fmt.Fprint(w, `{"status":"ok","data":{"attachment_id":"saved"}}`)
	}))
	defer srv.Close()
	api := New(srv.URL, time.Second, nil)
	out, err := api.UploadFile(t.Context(), http.MethodPost, "/api/v1/file", nil, FileUpload{Path: path})
	if err != nil || out.(map[string]any)["attachment_id"] != "saved" {
		t.Fatalf("lost confirmed upload: %v, %v", out, err)
	}
}

func TestCleanupUploadReportsFailure(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "snapshot-*")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	var warnings bytes.Buffer
	cleanupUpload(f, &warnings)
	if !strings.Contains(warnings.String(), "upload cleanup warning") {
		t.Fatalf("missing close warning: %s", warnings.String())
	}
}

func TestUploadFileReplaysMultipartAfterRefresh(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("TMP", tmp)
	t.Setenv("TEMP", tmp)
	path := filepath.Join(tmp, "示例.png")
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
			if err := os.WriteFile(path, []byte("changed"), 0600); err != nil {
				t.Error(err)
			}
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
	if entries, err := os.ReadDir(tmp); err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		t.Errorf("unexpected files after upload: %v, %v", entries, err)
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
