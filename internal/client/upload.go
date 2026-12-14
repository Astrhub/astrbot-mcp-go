package client

import (
	"bytes"
	"context"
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

// UploadFile streams one multipart request and decodes the AstrBot response.
func (c *Client) UploadFile(ctx context.Context, method, path string, query map[string]string, upload FileUpload) (any, error) {
	info, err := os.Stat(upload.Path)
	if err != nil {
		return nil, fmt.Errorf("stat upload file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("upload path %q must be a regular file", upload.Path)
	}
	file, err := os.Open(upload.Path)
	if err != nil {
		return nil, fmt.Errorf("open upload file: %w", err)
	}
	defer file.Close()

	body, err := upload.multipartBody(file, info.Size())
	if err != nil {
		return nil, fmt.Errorf("prepare multipart upload: %w", err)
	}
	hc := *c.httpClient
	hc.Timeout = 120 * time.Second
	hc.CheckRedirect = checkUploadRedirect
	status, _, raw, err := c.doRaw(ctx, &hc, method, path, query, body, RequestOptions{})
	if err != nil {
		return nil, err
	}
	if status >= 300 && status < 400 {
		return nil, &APIError{StatusCode: status, Path: path, Message: "upload redirect was not followed"}
	}
	return decodeResponse(status, raw, path, false)
}

// Only replay file contents when the redirect preserves the method and origin.
func checkUploadRedirect(req *http.Request, via []*http.Request) error {
	first := via[0]
	if len(via) >= 10 || req.Method != first.Method || req.URL.Scheme != first.URL.Scheme || !strings.EqualFold(req.URL.Host, first.URL.Host) {
		return http.ErrUseLastResponse
	}
	return nil
}

func (upload FileUpload) multipartBody(file *os.File, size int64) (requestBody, error) {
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

	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	for key, value := range upload.Fields {
		if strings.TrimSpace(key) == "" || strings.ContainsAny(key, "\r\n") || key == upload.FieldName {
			return requestBody{}, fmt.Errorf("invalid or duplicate multipart field %q", key)
		}
		if err := writer.WriteField(key, value); err != nil {
			return requestBody{}, err
		}
	}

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
	if _, err := writer.CreatePart(headers); err != nil {
		return requestBody{}, err
	}
	// Buffer only the form framing and insert the file stream before the final boundary.
	offset := buf.Len()
	if err := writer.Close(); err != nil {
		return requestBody{}, err
	}
	framing := buf.Bytes()
	return requestBody{
		contentType: writer.FormDataContentType(),
		length:      int64(len(framing)) + size,
		newReader: func() io.Reader {
			return io.MultiReader(
				bytes.NewReader(framing[:offset]),
				io.NewSectionReader(file, 0, size),
				bytes.NewReader(framing[offset:]),
			)
		},
	}, nil
}
