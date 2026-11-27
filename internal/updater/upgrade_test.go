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

func TestCheckRequiresGitHubAssetSHA256Digest(t *testing.T) {
	originalTransport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = originalTransport })

	assetName := fmt.Sprintf("astrbot-mcp_v1.0.0_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	if runtime.GOOS == "windows" {
		assetName = strings.TrimSuffix(assetName, ".tar.gz") + ".exe"
	}
	validDigest := "sha256:9081a0da1879d190bf43445549be573a15d2bdfb242ae21a514a87041a1c4afe"
	tests := []struct {
		name      string
		digest    string
		wantError bool
	}{
		{name: "valid asset digest", digest: validDigest},
		{name: "missing asset digest", digest: "", wantError: true},
		{name: "invalid asset digest", digest: "sha256:not-a-hex-digest", wantError: true},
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
						{"name":%q,"browser_download_url":"https://example.com/asset","digest":%q}
					]
				}`, assetName, tt.digest)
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
				if err == nil || !strings.Contains(err.Error(), "sha256 digest") {
					t.Fatalf("expected sha256 digest error, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Run failed: %v", err)
			}
			if res.AssetName != assetName || res.LatestVersion != "v1.0.0" {
				t.Fatalf("unexpected result: %+v", res)
			}
		})
	}
}
