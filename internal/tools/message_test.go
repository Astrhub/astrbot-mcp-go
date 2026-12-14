package tools

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Astrhub/astrbot-mcp-go/internal/capability"
	"github.com/Astrhub/astrbot-mcp-go/internal/client"
	"github.com/Astrhub/astrbot-mcp-go/internal/engine"
)

func messageCaller(t *testing.T, mode capability.Mode, handler http.HandlerFunc) func(string, map[string]any) (any, error) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	gate, err := capability.NewGate(mode, "")
	if err != nil {
		t.Fatal(err)
	}
	cat := engine.NewCatalog()
	RegisterAll(cat, &Deps{Client: client.New(srv.URL, time.Second, nil), Gate: gate})
	return func(name string, args map[string]any) (any, error) {
		return cat.Call(t.Context(), gate, nil, name, args)
	}
}

func messageFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(path, []byte("notes"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMessageTextAndExistingParts(t *testing.T) {
	parts := []any{
		map[string]any{"type": "reply", "message_id": 42.0, "selected_text": "quote"},
		map[string]any{"type": "plain", "text": "look "},
		map[string]any{"type": "image", "attachment_id": "img"},
		map[string]any{"type": "record", "attachment_id": "rec"},
		map[string]any{"type": "video", "attachment_id": "vid"},
		map[string]any{"type": "file", "attachment_id": "doc", "filename": "file.pdf"},
		map[string]any{"type": "button_interaction", "callback_data": "opaque", "source_message_id": "src"},
		map[string]any{"type": "nodes", "data": []any{map[string]any{"extra": true}}},
	}
	for _, message := range []any{"/help", parts} {
		checkRequest := func(r *http.Request, path string) {
			t.Helper()
			if r.Method != http.MethodPost || r.URL.Path != path {
				t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			}
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !reflect.DeepEqual(body["message"], message) {
				t.Errorf("message = %#v, want %#v, err = %v", body["message"], message, err)
			}
		}
		chat := messageCaller(t, capability.ModeDev, func(w http.ResponseWriter, r *http.Request) {
			checkRequest(r, "/api/v1/chat")
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\ndata: %s\n\n", `{"type":"plain","data":"ok"}`, `{"type":"end"}`)
		})
		value, err := chat("chat_with_astrbot", map[string]any{"message": message, "session_id": "sess"})
		result, _ := value.(map[string]any)
		if err != nil || result["reply"] != "ok" || result["completed"] != true {
			t.Fatalf("unexpected chat result: %v, %v", value, err)
		}

		im := messageCaller(t, capability.ModeFull, func(w http.ResponseWriter, r *http.Request) {
			checkRequest(r, "/api/v1/im/messages")
			fmt.Fprint(w, `{"status":"ok","data":{"sent":true}}`)
		})
		value, err = im("send_im_message", map[string]any{"message": message, "umo": "test:GroupMessage:1"})
		if err != nil || !reflect.DeepEqual(value, map[string]any{"sent": true}) {
			t.Fatalf("unexpected IM result: %v, %v", value, err)
		}
	}
}

func TestMessageUploadAndSend(t *testing.T) {
	path := messageFile(t)
	call := messageCaller(t, capability.ModeFull, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v1/file":
			file, header, err := r.FormFile("file")
			if err != nil {
				t.Error(err)
				return
			}
			defer file.Close()
			if data, err := io.ReadAll(file); err != nil || string(data) != "notes" || header.Filename != "notes.txt" {
				t.Errorf("unexpected upload: %s %q, %v", header.Filename, data, err)
			}
			fmt.Fprint(w, `{"status":"ok","data":{"attachment_id":"new","filename":"notes.txt","type":"file"}}`)
		case "POST /api/v1/im/messages":
			if _, err := io.Copy(w, r.Body); err != nil {
				t.Error(err)
			}
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
	})
	local := map[string]any{"type": "file", "local_path": path, "filename": "report.txt"}
	reply := map[string]any{"type": "reply", "message_id": "ref"}
	image := map[string]any{"type": "image", "attachment_id": "existing"}
	args := map[string]any{"umo": "test:GroupMessage:1", "message": []any{reply, local, image}}
	got, err := call("send_im_message", args)
	want := map[string]any{"umo": args["umo"], "message": []any{
		reply, map[string]any{"type": "file", "attachment_id": "new", "filename": "report.txt"}, image,
	}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("sent %#v, want %#v, err = %v", got, want, err)
	}
	if local["local_path"] != path || local["attachment_id"] != nil || !reflect.DeepEqual(args["message"], []any{reply, local, image}) {
		t.Fatalf("caller input changed: %#v", args)
	}
}

func TestUploadFileReturnsMetadata(t *testing.T) {
	call := messageCaller(t, capability.ModeFull, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/file" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
		fmt.Fprint(w, `{"status":"ok","data":{"attachment_id":"a1","filename":"notes.txt","stored_filename":"unique.txt","type":"file"}}`)
	})
	got, err := call("upload_file", map[string]any{"file_path": messageFile(t)})
	want := map[string]any{"attachment_id": "a1", "filename": "notes.txt", "stored_filename": "unique.txt", "type": "file"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("upload = %#v, want %#v, err = %v", got, want, err)
	}
}

func TestMessageValidationBeforeUploadOrSessionCreation(t *testing.T) {
	call := messageCaller(t, capability.ModeFull, func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid message reached the instance: %s", r.URL)
	})
	local := map[string]any{"type": "file", "local_path": messageFile(t)}
	for _, message := range []any{
		" ", 1, []any{}, []any{"text"}, []any{map[string]any{}},
		[]any{map[string]any{"type": "reply", "message_id": "only"}},
		[]any{local, map[string]any{"type": "plain", "text": ""}},
		[]any{local, map[string]any{"type": "reply"}},
		[]any{local, map[string]any{"type": "button_interaction"}},
		[]any{local, map[string]any{"type": "image"}},
		[]any{local, map[string]any{"type": "file", "local_path": " "}},
		[]any{local, map[string]any{"type": "custom", "local_path": "private.txt"}},
		[]any{local, map[string]any{"type": "video", "attachment_id": " "}},
		[]any{local, map[string]any{"type": "record", "attachment_id": "a", "local_path": "b"}},
	} {
		if _, err := call("chat_with_astrbot", map[string]any{"message": message}); err == nil {
			t.Errorf("accepted invalid message: %#v", message)
		}
	}
}

func TestMessageLocalFilesRequireFullMode(t *testing.T) {
	call := messageCaller(t, capability.ModeDev, func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("dev mode uploaded a file or created a session: %s", r.URL)
	})
	path := messageFile(t)
	for name, args := range map[string]map[string]any{
		"upload_file":       {"file_path": path},
		"chat_with_astrbot": {"message": []any{map[string]any{"type": "file", "local_path": path}}},
	} {
		if _, err := call(name, args); err == nil || !strings.Contains(err.Error(), "full") {
			t.Errorf("%s should require full mode, got %v", name, err)
		}
	}
}

func TestDashboardSessionBeforeUpload(t *testing.T) {
	path := messageFile(t)
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		wantErr string
	}{
		{"missing route", 404, "", "HTTP 404"},
		{"missing ID", 200, `{"status":"ok","data":{}}`, "missing session_id"},
		{"success", 200, `{"status":"ok","data":{"session_id":"new-session"}}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests []string
			call := messageCaller(t, capability.ModeFull, func(w http.ResponseWriter, r *http.Request) {
				requests = append(requests, r.URL.Path)
				switch r.URL.Path {
				case "/api/v1/chat/sessions/new":
					w.WriteHeader(tc.status)
					fmt.Fprint(w, tc.body)
				case "/api/v1/file":
					fmt.Fprint(w, `{"status":"ok","data":{"attachment_id":"new-file"}}`)
				case "/api/v1/chat":
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["session_id"] != "new-session" {
						t.Errorf("unexpected chat: %v, %v", body, err)
					}
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "data: {\"type\":\"end\"}\n\n")
				}
			})
			parts := []any{map[string]any{"type": "file", "local_path": path}}
			_, err := call("chat_with_astrbot", map[string]any{"message": parts})
			want := []string{"/api/v1/chat/sessions/new"}
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				want = append(want, "/api/v1/file", "/api/v1/chat")
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("want %q, got %v", tc.wantErr, err)
			}
			if !reflect.DeepEqual(requests, want) {
				t.Fatalf("got requests %v, want %v", requests, want)
			}
		})
	}
}

func TestMessagePartialUploadPreservesReceipts(t *testing.T) {
	call := messageCaller(t, capability.ModeFull, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/file" {
			t.Errorf("unexpected request: %s", r.URL)
		}
		fmt.Fprint(w, `{"status":"ok","data":{"attachment_id":"new"}}`)
	})
	path := messageFile(t)
	parts := []any{
		map[string]any{"type": "file", "attachment_id": "existing"},
		map[string]any{"type": "file", "local_path": path},
		map[string]any{"type": "file", "local_path": path + ".missing"},
	}
	_, err := call("send_im_message", map[string]any{"umo": "test:FriendMessage:123", "message": parts})
	var failed *MessageError
	want := []UploadReceipt{{PartIndex: 1, AttachmentID: "new"}}
	if !errors.As(err, &failed) || !errors.Is(err, os.ErrNotExist) || !reflect.DeepEqual(failed.Uploads, want) {
		t.Fatalf("missing receipts or cause: %#v", err)
	}
}

func TestMessageMissingAttachmentIDStopsSend(t *testing.T) {
	call := messageCaller(t, capability.ModeFull, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/file" {
			t.Errorf("unexpected request after failed upload: %s", r.URL)
		}
		fmt.Fprint(w, `{"status":"ok","data":{"filename":"notes.txt","type":"file"}}`)
	})
	message := []any{map[string]any{"type": "file", "local_path": messageFile(t)}}
	_, err := call("chat_with_astrbot", map[string]any{"session_id": "existing", "message": message})
	if err == nil || !strings.Contains(err.Error(), "attachment_id") {
		t.Fatalf("expected missing attachment_id error, got %v", err)
	}
}
