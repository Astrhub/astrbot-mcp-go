package updater

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestCheckRequiresTaggedChecksumAsset(t *testing.T) {
	originalTransport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = originalTransport })

	archiveName := fmt.Sprintf("astrbot-mcp_v1.0.0_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	if runtime.GOOS == "windows" {
		archiveName = strings.TrimSuffix(archiveName, ".tar.gz") + ".zip"
	}
	tests := []struct {
		name         string
		checksumName string
		wantError    bool
	}{
		{name: "tagged checksum", checksumName: "astrbot-mcp_v1.0.0_SHA256SUMS.txt"},
		{name: "legacy checksum", checksumName: "SHA256SUMS.txt", wantError: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Host != "api.github.com" || req.URL.Path != "/repos/Astrhub/astrbot-mcp-go/releases/tags/v1.0.0" {
					t.Fatalf("unexpected request URL: %s", req.URL)
				}
				body := fmt.Sprintf(`{
					"tag_name":"v1.0.0",
					"assets":[
						{"name":%q,"browser_download_url":"https://example.com/archive"},
						{"name":%q,"browser_download_url":"https://example.com/checksums"}
					]
				}`, archiveName, tt.checksumName)
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(body)),
					Header:     make(http.Header),
				}, nil
			})

			res, err := Run(context.Background(), Options{
				CurrentVersion: "v0.9.0",
				TargetVersion:  "v1.0.0",
				CheckOnly:      true,
			})
			if tt.wantError {
				if err == nil || !strings.Contains(err.Error(), "no checksum asset") {
					t.Fatalf("expected tagged checksum error, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Run failed: %v", err)
			}
			if res.AssetName != archiveName || res.LatestVersion != "v1.0.0" {
				t.Fatalf("unexpected result: %+v", res)
			}
		})
	}
}
