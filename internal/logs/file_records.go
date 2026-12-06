package logs

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
)

// System log files use the process's local wall clock and abbreviated severity names.
var fileHeader = regexp.MustCompile(`^\[([0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]{3})\] \[[^\]\r\n]*\] \[([A-Z]+)\]`)
var fileLevels = map[string]string{"DBUG": "DEBUG", "WARN": "WARNING", "ERRO": "ERROR", "CRIT": "CRITICAL"}

// readLogLine drains a whole physical line, retaining a bounded prefix for header detection.
func readLogLine(ctx context.Context, reader *bufio.Reader) ([]byte, bool, error) {
	var line []byte
	var oversize bool
	for {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		part, err := reader.ReadSlice('\n')
		if err != nil && err != io.EOF && err != bufio.ErrBufferFull {
			return nil, false, err
		}
		if err == io.EOF && len(line) == 0 && len(part) == 0 {
			return nil, false, io.EOF
		}
		if line == nil && err != bufio.ErrBufferFull {
			line = part
		} else {
			// Allow for a CRLF delimiter at the exact record limit.
			n := min(len(part), maxRecordBytes+2-len(line))
			oversize = oversize || n < len(part)
			line = append(line, part[:n]...)
		}
		if err != bufio.ErrBufferFull {
			line = bytes.TrimSuffix(bytes.TrimSuffix(line, []byte{'\n'}), []byte{'\r'})
			if len(line) > maxRecordBytes {
				return line[:maxRecordBytes], true, nil
			}
			return line, oversize, nil
		}
	}
}

func scanFile(ctx context.Context, input io.Reader, loc *time.Location, q FileQuery, c *collector, res *FileResult) error {
	reader := bufio.NewReaderSize(input, 64<<10)
	var current Entry
	var message strings.Builder
	var recordBytes int
	var seen, keep bool
	flush := func() {
		if keep {
			current.Message = message.String()
			c.add(current)
		}
		message.Reset()
	}
	for {
		line, oversize, err := readLogLine(ctx, reader)
		if err == io.EOF {
			flush()
			return nil
		}
		if err != nil {
			return err
		}
		length := len(line)
		m := fileHeader.FindSubmatchIndex(line)
		if m != nil {
			flush()
			seen = true
			t, err := time.ParseInLocation("2006-01-02 15:04:05.000", string(line[m[2]:m[3]]), loc)
			if err != nil {
				return fmt.Errorf("invalid log timestamp: %w", err)
			}
			res.Scanned++
			keep = (q.Since == nil || !t.Before(*q.Since)) && (q.Before == nil || t.Before(*q.Before))
			if !keep {
				continue
			}
			res.Window++
			recordBytes = 0
			level := string(line[m[4]:m[5]])
			if full := fileLevels[level]; full != "" {
				level = full
			}
			current = Entry{Level: level, Time: t.Format(time.RFC3339Nano), Type: "file"}
			if q.Options.View != "raw" {
				line = line[m[3]+2:]
			}
		} else {
			if !seen && len(bytes.TrimSpace(line)) != 0 {
				return fmt.Errorf("unrecognized AstrBot log header")
			}
			if !keep {
				continue
			}
			length++ // Include the newline preceding a continuation.
		}
		if oversize || length > maxRecordBytes-recordBytes {
			res.SkippedOversize++
			keep = false
			message.Reset()
			continue
		}
		recordBytes += length
		if m == nil {
			message.WriteByte('\n')
		}
		message.Write(line)
	}
}
