package logs

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"
	"unicode/utf8"
)

func writeFixture(t *testing.T, dir, name, contents string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestRetainedLogWindowAcrossMidnight(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir, "cmd_config.json", "\ufeff"+`{"log_file":{"enable":true,"path":"bot.log"}}`)
	line := func(stamp, level, text string) string {
		return fmt.Sprintf("[%s] [Core] [%s] [audit:8]: %s\n", stamp, level, text)
	}
	writeFixture(t, dir, "bot.2026-12-01_12-00-00_000000.log", line("2026-12-01 23:59:58.999", "WARN", "outside")+line("2026-12-01 23:59:59.000", "ERRO", "one")+"line with needle\n")
	writeFixture(t, dir, "bot.log", line("2026-12-02 00:00:00.000", "ERRO", "needle sk-1234567890abcdefghij")+line("2026-12-02 00:00:00.100", "INFO", "needle other level")+line("2026-12-02 00:00:01.000", "ERRO", "needle excluded endpoint"))
	writeFixture(t, dir, "bot.debug.log", "not a rotation\n")
	start := time.Date(2026, 12, 1, 15, 59, 59, 0, time.UTC)
	end := start.Add(2 * time.Second)
	q := FileQuery{Since: &start, Before: &end, Options: Options{Limit: 5, Redact: true, Level: "ERROR", Query: "needle"}}
	out, err := (FileSource{DataDir: dir, Zone: "Asia/Shanghai"}).Search(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	if out.FilesRead != 2 || out.Scanned != 5 || out.Window != 3 || out.Matched != 2 || out.Count != 2 {
		t.Fatalf("unexpected query result: %+v", out)
	}
	if !strings.Contains(out.Logs[0].Message, "one\nline with needle") || !strings.Contains(out.Logs[1].Message, "***REDACTED***") || out.Logs[0].Time != "2026-12-01T23:59:59+08:00" {
		t.Fatalf("incorrect timestamp, continuation or redaction: %+v", out.Logs)
	}
}

func TestFileSearchConfinedAndNeverSilentlyEmpty(t *testing.T) {
	dir := t.TempDir()
	src := FileSource{DataDir: dir}
	q := FileQuery{Options: Options{Limit: 1}}
	for _, config := range []string{`{"log_file_enable":false}`, `{"log_file_enable":true,"log_file":null}`, `{"log_file_enable":true,"log_file_path":"../outside.log"}`, `{"log_file_enable":true,"log_file_path":"missing.log"}`} {
		writeFixture(t, dir, "cmd_config.json", config)
		if _, err := src.Search(context.Background(), q); err == nil {
			t.Fatal("expected a configuration or file error")
		}
	}
	external := t.TempDir()
	writeFixture(t, external, "other.log", "unrelated file\n")
	if err := os.Symlink(external, filepath.Join(dir, "link")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	writeFixture(t, dir, "cmd_config.json", `{"log_file_enable":true,"log_file_path":"link/other.log"}`)
	if _, err := src.Search(context.Background(), q); err == nil {
		t.Fatal("external symlink was followed")
	}
}

func TestFileLogByteBudgetKeepsCountsAndUTF8(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir, "cmd_config.json", `{"log_file_enable":true,"log_file_path":"bot.log"}`)
	line := "[2026-01-02 12:34:56.000] [Core] [INFO] [test:1]: "
	writeFixture(t, dir, "bot.log", line+"first\n"+line+strings.Repeat("中", fileOutputBytes/3+8)+"\n")
	src := FileSource{DataDir: dir, Zone: "UTC"}
	result, err := src.Search(context.Background(), FileQuery{Options: Options{Limit: 2}})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Limited || result.Matched != 2 || result.Count != 1 || !result.Logs[0].Truncated || len(result.Logs[0].Message) > fileOutputBytes || !utf8.ValidString(result.Logs[0].Message) {
		t.Fatal("file byte limit did not preserve the matched count and a valid Unicode tail")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := src.Search(ctx, FileQuery{Options: Options{Limit: 1}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled scan returned %v", err)
	}
}

func TestFileSearchRejectsOverBudgetSetsBeforeReadingLogs(t *testing.T) {
	for _, kind := range []string{"files", "bytes"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			writeFixture(t, dir, "cmd_config.json", `{"log_file_enable":true,"log_file_path":"bot.log"}`)
			writeFixture(t, dir, "bot.log", "not a log header\n")
			if kind == "files" {
				for i := 0; i < 16; i++ {
					writeFixture(t, dir, fmt.Sprintf("bot.2026-01-01_00-00-00_%06d.log", i), "")
				}
			} else {
				archive := "bot.2026-01-01_00-00-00_000000.log"
				writeFixture(t, dir, archive, "")
				for _, name := range []string{archive, "bot.log"} {
					if err := os.Truncate(filepath.Join(dir, name), (64<<20)+1); err != nil {
						t.Fatal(err)
					}
				}
			}
			_, err := (FileSource{DataDir: dir}).Search(t.Context(), FileQuery{Options: Options{Limit: 1}})
			if err == nil || !strings.Contains(err.Error(), "scan limit") {
				t.Fatalf("expected %s limit before reading log contents, got %v", kind, err)
			}
		})
	}
}

func TestFileScanContinuesAfterOversizeRecords(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir, "cmd_config.json", `{"log_file_enable":true,"log_file_path":"bot.log"}`)
	prefix := "[2026-01-02 00:00:00.000] [Core] [INFO] [test:1]: "
	last := "[2026-01-03 00:00:00.000] [Core] [INFO] [test:1]: "
	half := strings.Repeat("x", maxRecordBytes/2)
	writeFixture(t, dir, "bot.log", prefix+"match before\r\n"+prefix+half+half+"\n"+prefix+"match hidden\n"+half+"\n"+half+"\nstill hidden\n"+last+"match after")
	source := FileSource{DataDir: dir, Zone: "UTC"}
	query := FileQuery{Options: Options{Limit: 10, Query: "match"}}
	result, err := source.Search(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	if result.Complete || result.SkippedOversize != 2 || result.Scanned != 4 || result.Window != 4 || result.Matched != 2 || result.Count != 2 {
		t.Fatalf("wrong partial scan counts: complete=%t skipped=%d scanned=%d window=%d matched=%d count=%d", result.Complete, result.SkippedOversize, result.Scanned, result.Window, result.Matched, result.Count)
	}
	if !strings.HasSuffix(result.Logs[0].Message, "match before") || !strings.HasSuffix(result.Logs[1].Message, "match after") {
		t.Fatal("valid neighbors were lost or an oversized record was included")
	}
	since := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
	query.Since = &since
	result, err = source.Search(t.Context(), query)
	if err != nil || !result.Complete || result.SkippedOversize != 0 || result.Scanned != 4 || result.Window != 1 || result.Matched != 1 {
		t.Fatalf("oversize data outside the window affected results: %+v, %v", result, err)
	}
}

func TestFileLineSizeBoundaryAndReadError(t *testing.T) {
	reader := bufio.NewReaderSize(strings.NewReader(strings.Repeat("x", maxRecordBytes)+"\r\nlast"), 64<<10)
	line, oversize, err := readLogLine(t.Context(), reader)
	if err != nil || oversize || len(line) != maxRecordBytes {
		t.Fatalf("exact-size CRLF line: length=%d oversize=%t err=%v", len(line), oversize, err)
	}
	line, oversize, err = readLogLine(t.Context(), reader)
	if err != nil || oversize || string(line) != "last" {
		t.Fatalf("unterminated final line: %q, %v", line, err)
	}
	failure := errors.New("log read failed")
	reader.Reset(io.MultiReader(strings.NewReader("partial line"), iotest.ErrReader(failure)))
	if _, _, err := readLogLine(t.Context(), reader); !errors.Is(err, failure) {
		t.Fatalf("I/O error was treated as a complete line: %v", err)
	}
}
