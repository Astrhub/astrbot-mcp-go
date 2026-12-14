package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// FileUpload describes one local file and its accompanying multipart fields.
type FileUpload struct {
	Path      string
	Filename  string
	FieldName string
	Fields    map[string]string
}

// UploadFile replays the same multipart bytes across redirects and authentication refreshes.
func (c *Client) UploadFile(ctx context.Context, method, path string, query map[string]string, upload FileUpload) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	info, err := os.Stat(upload.Path)
	if err != nil {
		return nil, fmt.Errorf("stat upload file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("upload path %q must be a regular file", upload.Path)
	}
	snapshot, err := os.CreateTemp("", "astrbot-mcp-upload-*")
	if err != nil {
		return nil, fmt.Errorf("create upload snapshot: %w", err)
	}
	defer cleanupUpload(snapshot, os.Stderr)

	body, err := upload.multipartBody(ctx, snapshot, info.Size())
	if err != nil {
		return nil, fmt.Errorf("prepare multipart upload: %w", err)
	}
	status, _, raw, err := c.doRaw(ctx, method, path, query, body, RequestOptions{Timeout: 120 * time.Second})
	if err != nil {
		return nil, err
	}
	return decodeResponse(status, raw, path, false)
}

// Cleanup warnings are local and must not turn a committed upload into a failed request.
func cleanupUpload(snapshot *os.File, warnings io.Writer) {
	closeErr := snapshot.Close()
	removeErr := os.Remove(snapshot.Name())
	if errors.Is(removeErr, os.ErrNotExist) {
		removeErr = nil
	}
	if err := errors.Join(closeErr, removeErr); err != nil {
		fmt.Fprintf(warnings, "astrbot-mcp upload cleanup warning: %v\n", err)
	}
}

type uploadReader struct {
	ctx    context.Context
	source io.Reader
}

func (r uploadReader) Read(buf []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.source.Read(buf)
}

func (upload FileUpload) multipartBody(ctx context.Context, snapshot *os.File, size int64) (requestBody, error) {
	if upload.FieldName == "" {
		upload.FieldName = "file"
	}
	filename := upload.Filename
	if filename == "" {
		filename = filepath.Base(upload.Path)
	}
	if strings.ContainsAny(upload.FieldName, "\r\n") || strings.ContainsAny(filename, "\r\n") {
		return requestBody{}, fmt.Errorf("multipart field and file names cannot contain line breaks")
	}

	writer := multipart.NewWriter(snapshot)
	for key, value := range upload.Fields {
		if strings.TrimSpace(key) == "" || strings.ContainsAny(key, "\r\n") || key == upload.FieldName {
			return requestBody{}, fmt.Errorf("invalid or duplicate multipart field %q", key)
		}
		if err := writer.WriteField(key, value); err != nil {
			return requestBody{}, err
		}
	}

	file, err := os.Open(upload.Path)
	if err != nil {
		return requestBody{}, fmt.Errorf("open upload file: %w", err)
	}
	defer file.Close()

	// AstrBot uses the file part's MIME type to classify media attachments.
	contentType := mime.TypeByExtension(filepath.Ext(filename))
	if contentType == "" {
		var header [512]byte
		n, err := file.ReadAt(header[:], 0)
		if err != nil && err != io.EOF {
			return requestBody{}, err
		}
		contentType = http.DetectContentType(header[:n])
	}
	headers := make(textproto.MIMEHeader)
	headers.Set("Content-Disposition", multipart.FileContentDisposition(upload.FieldName, filename))
	headers.Set("Content-Type", contentType)
	part, err := writer.CreatePart(headers)
	if err != nil {
		return requestBody{}, err
	}
	if _, err := io.CopyN(part, uploadReader{ctx: ctx, source: file}, size); err != nil {
		return requestBody{}, fmt.Errorf("copy upload file: %w", err)
	}
	if err := writer.Close(); err != nil {
		return requestBody{}, err
	}
	length, err := snapshot.Seek(0, io.SeekCurrent)
	if err != nil {
		return requestBody{}, err
	}
	return requestBody{
		contentType: writer.FormDataContentType(),
		length:      length,
		newReader: func() io.Reader {
			return io.NewSectionReader(snapshot, 0, length)
		},
	}, nil
}
