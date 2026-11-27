package client

import (
	"bufio"
	"context"
	"errors"
	"io"
	"strings"
)

// SSEEvent represents a single decoded Server-Sent Event frame.
type SSEEvent struct {
	ID    string `json:"id,omitempty"`
	Event string `json:"event,omitempty"`
	Data  string `json:"data"`
}

// ReadSSE reads Server-Sent Events from r without scanner line-length caps.
// Returning false from onEvent stops reading cleanly.
func ReadSSE(ctx context.Context, r io.Reader, onEvent func(SSEEvent) bool) error {
	reader := bufio.NewReaderSize(r, 64*1024)
	var (
		id        string
		eventName string
		dataLines []string
	)

	flush := func() bool {
		if len(dataLines) == 0 && id == "" && eventName == "" {
			return true
		}
		ev := SSEEvent{
			ID:    id,
			Event: eventName,
			Data:  strings.Join(dataLines, "\n"),
		}
		id = ""
		eventName = ""
		dataLines = nil
		if ev.Data == "" && ev.Event == "" {
			return true
		}
		return onEvent(ev)
	}

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		line, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}

		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "" {
			if !flush() {
				return nil
			}
		} else if strings.HasPrefix(trimmed, ":") {
			// Comment/heartbeat frame; ignore.
		} else {
			field, value, hasColon := strings.Cut(trimmed, ":")
			if hasColon {
				if strings.HasPrefix(value, " ") {
					value = value[1:]
				}
				switch field {
				case "data":
					dataLines = append(dataLines, value)
				case "event":
					eventName = value
				case "id":
					id = value
				}
			}
		}

		if errors.Is(err, io.EOF) {
			flush()
			return nil
		}
	}
}
