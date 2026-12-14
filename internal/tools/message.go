package tools

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/Astrhub/astrbot-mcp-go/internal/capability"
	"github.com/Astrhub/astrbot-mcp-go/internal/client"
	"github.com/Astrhub/astrbot-mcp-go/internal/engine"
)

func messageSchema() map[string]any {
	part := engine.ObjectSchema(map[string]any{
		"type":              map[string]any{"type": "string", "description": "plain, image, record, video, file, reply, button_interaction or an instance-specific type. Extra fields are forwarded."},
		"text":              map[string]any{"type": "string", "description": "Required for plain."},
		"attachment_id":     map[string]any{"type": "string", "description": "Existing attachment ID for image, record, video or file. Omit when using local_path."},
		"local_path":        map[string]any{"type": "string", "description": "Upload a file from the MCP server host instead of supplying attachment_id (full mode)."},
		"filename":          map[string]any{"type": "string", "description": "Optional attachment display name."},
		"message_id":        map[string]any{"description": "Required string or numeric ID for reply. Include at least one non-reply part."},
		"selected_text":     map[string]any{"type": "string", "description": "Quoted text for reply."},
		"callback_data":     map[string]any{"type": "string", "description": "Required callback payload for button_interaction (AstrBot 4.29.4+)."},
		"source_message_id": map[string]any{"description": "Optional source message ID for button_interaction."},
	}, []string{"type"})
	return map[string]any{
		"description": "Text, a command such as /help, or an ordered array of message parts.",
		"oneOf": []any{
			map[string]any{"type": "string", "minLength": 1},
			map[string]any{"type": "array", "minItems": 1, "items": part},
		},
	}
}

func (d *Deps) validateMessage(args map[string]any) error {
	if _, ok := args["message"].(string); ok {
		return nil
	}
	parts, ok := args["message"].([]any)
	if !ok || len(parts) == 0 {
		return fmt.Errorf("message must be a string or a non-empty array of message parts")
	}

	version := d.Client.Target().Version
	hasContent := false
	for i, raw := range parts {
		part, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("message[%d] must be an object", i)
		}
		kind := engine.ArgString(part, "type", "")
		if err := validatePart(kind, part, version); err != nil {
			return fmt.Errorf("message[%d]: %w", i, err)
		}
		if kind != "reply" {
			hasContent = true
		}
	}
	if !hasContent {
		return fmt.Errorf("reply requires at least one content part")
	}
	return nil
}

func validatePart(kind string, part map[string]any, version string) error {
	_, local := part["local_path"]
	switch kind {
	case "":
		return fmt.Errorf("type must be a non-empty string")
	case "image", "record", "video", "file":
		_, existing := part["attachment_id"]
		if existing == local {
			return fmt.Errorf("%s requires exactly one of attachment_id or local_path", kind)
		}
		if local && engine.ArgString(part, "local_path", "") == "" {
			return fmt.Errorf("local_path must be a non-empty string")
		}
		if existing && engine.ArgString(part, "attachment_id", "") == "" {
			return fmt.Errorf("attachment_id must be a non-empty string")
		}
		if _, ok := part["filename"]; ok && engine.ArgString(part, "filename", "") == "" {
			return fmt.Errorf("filename must be a non-empty string")
		}
		return nil
	case "plain":
		if engine.ArgString(part, "text", "") == "" {
			return fmt.Errorf("plain requires non-empty text")
		}
	case "reply":
		switch id := part["message_id"].(type) {
		case string:
			if strings.TrimSpace(id) == "" {
				return fmt.Errorf("reply requires a non-empty message_id")
			}
		case int, int64, float64, json.Number:
		default:
			return fmt.Errorf("reply requires a string or numeric message_id")
		}
		if text, ok := part["selected_text"]; ok {
			if _, ok := text.(string); !ok {
				return fmt.Errorf("selected_text must be a string")
			}
		}
	case "button_interaction":
		if engine.ArgString(part, "callback_data", "") == "" {
			return fmt.Errorf("button_interaction requires callback_data")
		}
		// Older WebChat parsers silently drop button interactions from mixed messages.
		if astrBot4Before(version, 29, 4) {
			return fmt.Errorf("button_interaction requires AstrBot 4.29.4 or newer, connected to %s", version)
		}
	}
	if local {
		return fmt.Errorf("local_path is only supported for image, record, video and file")
	}
	return nil
}

func astrBot4Before(version string, minor, patch int) bool {
	var currentMinor, currentPatch int
	_, err := fmt.Sscanf(strings.TrimPrefix(version, "v"), "4.%d.%d", &currentMinor, &currentPatch)
	return err == nil && (currentMinor < minor || currentMinor == minor && currentPatch < patch)
}

// UploadReceipt identifies the attachment created for a zero-based message part.
type UploadReceipt struct {
	PartIndex    int    `json:"part_index"`
	AttachmentID string `json:"attachment_id"`
}

// MessageError preserves confirmed uploads when a later operation fails.
type MessageError struct {
	Uploads []UploadReceipt
	cause   error
}

func (e *MessageError) Error() string { return e.cause.Error() }
func (e *MessageError) Unwrap() error { return e.cause }

type preparedMessage struct {
	content any
	uploads []UploadReceipt
}

func (m preparedMessage) withReceipts(err error) error {
	if err == nil || len(m.uploads) == 0 {
		return err
	}
	return &MessageError{Uploads: m.uploads, cause: err}
}

// prepareMessage resolves local paths only after validation of the whole message.
func (d *Deps) prepareMessage(ctx context.Context, args map[string]any) (preparedMessage, error) {
	parts, ok := args["message"].([]any)
	if !ok {
		return preparedMessage{content: engine.ArgString(args, "message", "")}, nil
	}

	resolvedParts := make([]any, len(parts))
	message := preparedMessage{content: resolvedParts}
	for i, raw := range parts {
		part := raw.(map[string]any)
		path := engine.ArgString(part, "local_path", "")
		if path == "" {
			resolvedParts[i] = part
			continue
		}
		attachment, err := d.uploadAttachment(ctx, path)
		if err != nil {
			return preparedMessage{}, message.withReceipts(fmt.Errorf("message[%d]: %w", i, err))
		}
		id := engine.ArgString(attachment, "attachment_id", "")
		message.uploads = append(message.uploads, UploadReceipt{PartIndex: i, AttachmentID: id})
		resolved := maps.Clone(part)
		delete(resolved, "local_path")
		resolved["attachment_id"] = id
		if filename := engine.ArgString(attachment, "filename", ""); filename != "" && resolved["filename"] == nil {
			resolved["filename"] = filename
		}
		resolvedParts[i] = resolved
	}
	return message, nil
}

func (d *Deps) requireUpload() error {
	if err := d.Gate.Require(capability.ModeFull, "upload_file"); err != nil {
		return err
	}
	if reason := d.Client.Target().ToolChecks["upload_file"]; reason != "" {
		return &engine.UnavailableError{Tool: "upload_file", Reason: reason}
	}
	return nil
}

func (d *Deps) uploadAttachment(ctx context.Context, path string) (map[string]any, error) {
	if err := d.requireUpload(); err != nil {
		return nil, err
	}
	target := d.Client.Target()
	endpoint := "/api/v1/file"
	if target.UnavailableActions["upload_file"]["file"] != "" {
		endpoint = "/api/v1/files"
	}
	upload := client.FileUpload{Path: path}
	// Through 4.29.0-beta.1 AstrBot overwrites uploads with the same multipart filename.
	if astrBot4Before(target.Version, 29, 0) || strings.TrimPrefix(target.Version, "v") == "4.29.0-beta.1" {
		upload.Filename = legacyUploadName(filepath.Base(path))
	}
	result, err := d.Client.UploadFile(ctx, http.MethodPost, endpoint, nil, upload)
	if err != nil {
		return nil, err
	}
	attachment, _ := result.(map[string]any)
	if engine.ArgString(attachment, "attachment_id", "") == "" {
		return nil, fmt.Errorf("upload to %s returned no attachment_id", endpoint)
	}
	if upload.Filename != "" {
		attachment["stored_filename"] = attachment["filename"]
		attachment["filename"] = filepath.Base(path)
	}
	return attachment, nil
}

func legacyUploadName(filename string) string {
	prefix := rand.Text() + "_"
	if len(prefix)+len(filename) <= 255 {
		return prefix + filename
	}
	ext := filepath.Ext(filename)
	stem := strings.TrimSuffix(filename, ext)
	if len(prefix)+len(ext) >= 255 {
		return prefix
	}
	return prefix + strings.ToValidUTF8(stem[:255-len(prefix)-len(ext)], "") + ext
}
