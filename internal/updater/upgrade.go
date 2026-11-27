// Package updater downloads, verifies, and atomically replaces the astrbot-mcp binary from GitHub Releases.
package updater

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Options configures self-update from GitHub Releases.
type Options struct {
	Repo           string
	CurrentVersion string
	TargetVersion  string // empty means latest
	CheckOnly      bool
}

// Result summarizes an upgrade check or binary replacement.
type Result struct {
	Repo           string `json:"repo"`
	CurrentVersion string `json:"current_version"`
	LatestVersion  string `json:"latest_version"`
	AssetName      string `json:"asset_name,omitempty"`
	ExecutablePath string `json:"executable_path,omitempty"`
	Updated        bool   `json:"updated"`
	UpToDate       bool   `json:"up_to_date"`
}

type ghRelease struct {
	TagName string `json:"tag_name"`
	Assets  []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
	} `json:"assets"`
}

// Run checks for a newer GitHub Release and optionally atomically replaces the current binary.
func Run(ctx context.Context, opts Options) (Result, error) {
	repo := strings.TrimSpace(opts.Repo)
	if repo == "" {
		repo = "Astrhub/astrbot-mcp-go"
	}

	hc := &http.Client{Timeout: 60 * time.Second}
	apiURL := fmt.Sprintf("https://api.github.com/repos/%s/releases/latest", repo)
	if strings.TrimSpace(opts.TargetVersion) != "" {
		tag := strings.TrimSpace(opts.TargetVersion)
		if !strings.HasPrefix(tag, "v") {
			tag = "v" + tag
		}
		apiURL = fmt.Sprintf("https://api.github.com/repos/%s/releases/tags/%s", repo, tag)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "astrbot-mcp-updater")

	resp, err := hc.Do(req)
	if err != nil {
		return Result{}, fmt.Errorf("query GitHub release %s: %w", apiURL, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return Result{}, err
	}
	if resp.StatusCode >= 400 {
		return Result{}, fmt.Errorf("GitHub release query returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var rel ghRelease
	if err := json.Unmarshal(body, &rel); err != nil {
		return Result{}, fmt.Errorf("parse GitHub release JSON: %w", err)
	}

	exePath, err := os.Executable()
	if err != nil {
		return Result{}, fmt.Errorf("locate current executable: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}

	res := Result{
		Repo:           repo,
		CurrentVersion: opts.CurrentVersion,
		LatestVersion:  rel.TagName,
		ExecutablePath: exePath,
	}

	if normalizeVer(opts.CurrentVersion) == normalizeVer(rel.TagName) && opts.TargetVersion == "" {
		res.UpToDate = true
		return res, nil
	}

	ext := ".tar.gz"
	if runtime.GOOS == "windows" {
		ext = ".zip"
	}
	wantSuffix := fmt.Sprintf("_%s_%s%s", runtime.GOOS, runtime.GOARCH, ext)
	var assetURL, assetName, checksumURL string
	checksumName := fmt.Sprintf("astrbot-mcp_%s_SHA256SUMS.txt", rel.TagName)
	for _, a := range rel.Assets {
		if strings.HasSuffix(a.Name, wantSuffix) && strings.HasPrefix(a.Name, "astrbot-mcp_") {
			assetName = a.Name
			assetURL = a.BrowserDownloadURL
		}
		if a.Name == checksumName {
			checksumURL = a.BrowserDownloadURL
		}
	}
	if assetURL == "" {
		return res, fmt.Errorf("release %s has no asset matching *%s", rel.TagName, wantSuffix)
	}
	if checksumURL == "" {
		return res, fmt.Errorf("release %s has no checksum asset %s", rel.TagName, checksumName)
	}
	res.AssetName = assetName
	if opts.CheckOnly {
		return res, nil
	}

	archiveBytes, err := downloadBytes(ctx, hc, assetURL)
	if err != nil {
		return res, fmt.Errorf("download %s: %w", assetName, err)
	}
	sumBytes, err := downloadBytes(ctx, hc, checksumURL)
	if err != nil {
		return res, fmt.Errorf("download checksums: %w", err)
	}
	if err := verifyChecksum(archiveBytes, assetName, string(sumBytes)); err != nil {
		return res, err
	}
	binName := "astrbot-mcp"
	if runtime.GOOS == "windows" {
		binName = "astrbot-mcp.exe"
	}
	var binBytes []byte
	if runtime.GOOS == "windows" {
		binBytes, err = extractFromZip(archiveBytes, binName)
	} else {
		binBytes, err = extractFromTarGz(archiveBytes, binName)
	}
	if err != nil {
		return res, fmt.Errorf("extract %s from %s: %w", binName, assetName, err)
	}

	if err := replaceBinary(exePath, binBytes); err != nil {
		return res, err
	}
	res.Updated = true
	return res, nil
}

func downloadBytes(ctx context.Context, hc *http.Client, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "astrbot-mcp-updater")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 128<<20))
}

func verifyChecksum(data []byte, assetName, checksums string) error {
	sum := sha256.Sum256(data)
	got := hex.EncodeToString(sum[:])
	for _, line := range strings.Split(checksums, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && strings.TrimPrefix(fields[1], "*") == assetName {
			if !strings.EqualFold(fields[0], got) {
				return fmt.Errorf("checksum mismatch for %s: got %s want %s", assetName, got, fields[0])
			}
			return nil
		}
	}
	return fmt.Errorf("checksum entry for %s not found in SHA256SUMS", assetName)
}

func extractFromTarGz(archive []byte, target string) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if filepath.Base(hdr.Name) == target && hdr.Typeflag == tar.TypeReg {
			return io.ReadAll(io.LimitReader(tr, 128<<20))
		}
	}
	return nil, fmt.Errorf("binary %s not found in tar.gz archive", target)
}

func extractFromZip(archive []byte, target string) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, err
	}
	for _, f := range zr.File {
		if filepath.Base(f.Name) == target {
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			defer rc.Close()
			return io.ReadAll(io.LimitReader(rc, 128<<20))
		}
	}
	return nil, fmt.Errorf("binary %s not found in zip archive", target)
}

func replaceBinary(exePath string, content []byte) error {
	dir := filepath.Dir(exePath)
	tmp, err := os.CreateTemp(dir, ".astrbot-mcp-update-*")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(content); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := tmp.Chmod(0o755); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return err
	}

	if runtime.GOOS == "windows" {
		backup := exePath + ".old"
		_ = os.Remove(backup)
		if err := os.Rename(exePath, backup); err != nil {
			os.Remove(tmpPath)
			return fmt.Errorf("move old executable: %w", err)
		}
		if err := os.Rename(tmpPath, exePath); err != nil {
			_ = os.Rename(backup, exePath)
			os.Remove(tmpPath)
			return fmt.Errorf("install new executable: %w", err)
		}
		return nil
	}

	if err := os.Rename(tmpPath, exePath); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("replace executable %s: %w", exePath, err)
	}
	return nil
}

func normalizeVer(v string) string {
	return strings.TrimPrefix(strings.TrimSpace(v), "v")
}
