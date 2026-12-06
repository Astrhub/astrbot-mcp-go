package logs

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"
)

// FileSource identifies the AstrBot data directory and clock of a supervised child.
type FileSource struct{ DataDir, Zone string }

// FileSearch runs a retained-file query against one bound instance.
type FileSearch func(context.Context, FileQuery) (FileResult, error)

type FileQuery struct {
	Since   *time.Time `json:"since,omitempty"`
	Before  *time.Time `json:"before,omitempty"`
	Options Options    `json:"options"`
}

type FileResult struct {
	Source    string  `json:"source"`
	View      string  `json:"view"`
	FilesRead int     `json:"files_read"`
	Scanned   int     `json:"scanned_count"`
	Window    int     `json:"window_count"`
	Total     int     `json:"total_count"`
	Matched   int     `json:"matched_count"`
	Count     int     `json:"count"`
	Limited   bool    `json:"output_limited,omitempty"`
	Logs      []Entry `json:"logs"`
}

const (
	fileOutputBytes        = 1 << 20
	maxRecordBytes         = 8 << 20
	maxScanFiles           = 16
	maxScanBytes     int64 = 128 << 20
	maxLogDirEntries       = 4096
)

// System log files use the process's local wall clock and abbreviated severity names.
var fileHeader = regexp.MustCompile(`^\[([0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]{3})\] \[[^\]\r\n]*\] \[([A-Z]+)\]`)
var fileLevels = map[string]string{"DBUG": "DEBUG", "WARN": "WARNING", "ERRO": "ERROR", "CRIT": "CRITICAL"}

// Search scans the retained Loguru files in rotation order; it never accepts a path from a tool caller.
func (s FileSource) Search(ctx context.Context, q FileQuery) (FileResult, error) {
	var res FileResult
	if err := ctx.Err(); err != nil {
		return res, err
	}
	if s.DataDir == "" {
		return res, fmt.Errorf("no supervised AstrBot data directory")
	}
	if q.Since != nil && q.Before != nil && !q.Before.After(*q.Since) {
		return res, fmt.Errorf("before must be later than since")
	}
	if q.Options.Limit < 1 || q.Options.Limit > 1000 {
		return res, fmt.Errorf("file log limit must be in 1..1000")
	}
	loc := time.Local
	if s.Zone != "" {
		var err error
		loc, err = time.LoadLocation(strings.TrimPrefix(s.Zone, ":"))
		if err != nil {
			return res, fmt.Errorf("load AstrBot log time zone: %w", err)
		}
	}
	root, err := os.OpenRoot(s.DataDir)
	if err != nil {
		return res, fmt.Errorf("open AstrBot data directory: %w", err)
	}
	defer root.Close()
	path, err := configuredLog(root)
	if err != nil {
		return res, err
	}
	dir, err := root.OpenRoot(filepath.Dir(path))
	if err != nil {
		return res, fmt.Errorf("open log directory: %w", err)
	}
	defer dir.Close()
	base := filepath.Base(path)
	names, err := logFiles(ctx, dir, base)
	if err != nil {
		return res, err
	}
	// Pin the files and their lengths so a later rotation cannot skip or duplicate archived records.
	type snapshot struct {
		name string
		file *os.File
		size int64
	}
	files := make([]snapshot, 0, len(names))
	defer func() {
		for _, file := range files {
			file.file.Close()
		}
	}()
	var scanBytes int64
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		f, info, err := openRegular(dir, name)
		if err != nil {
			return res, err
		}
		files = append(files, snapshot{name, f, info.Size()})
		if info.Size() > maxScanBytes-scanBytes {
			return res, fmt.Errorf("retained log files exceed the scan limit of %d MiB; no log contents were read", maxScanBytes>>20)
		}
		scanBytes += info.Size()
	}
	current, err := logFiles(ctx, dir, base)
	if err != nil {
		return res, err
	}
	if !slices.Equal(names, current) {
		return res, fmt.Errorf("AstrBot log files rotated during opening; retry the query")
	}
	c := newCollector(q.Options, fileOutputBytes)
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return FileResult{}, err
		}
		if err := scanFile(ctx, io.NewSectionReader(file.file, 0, file.size), loc, q, c, &res); err != nil {
			return FileResult{}, fmt.Errorf("read AstrBot log %s: %w", file.name, err)
		}
		res.FilesRead++
	}
	res.Source, res.View = "file", q.Options.View
	res.Total, res.Matched, res.Logs, res.Limited = res.Window, c.matched, c.entries, c.limited
	res.Count = len(res.Logs)
	return res, nil
}

func configuredLog(root *os.Root) (string, error) {
	f, _, err := openRegular(root, "cmd_config.json")
	if err != nil {
		return "", fmt.Errorf("open AstrBot logging configuration: %w", err)
	}
	defer f.Close()
	var cfg struct {
		Enabled bool            `json:"log_file_enable"`
		Path    string          `json:"log_file_path"`
		File    json.RawMessage `json:"log_file"`
	}
	reader := bufio.NewReader(f)
	if prefix, _ := reader.Peek(3); string(prefix) == "\xef\xbb\xbf" {
		_, _ = reader.Discard(3)
	}
	if err := json.NewDecoder(reader).Decode(&cfg); err != nil {
		return "", fmt.Errorf("decode AstrBot logging configuration: %w", err)
	}
	if cfg.File != nil {
		var nested struct {
			Enable bool   `json:"enable"`
			Path   string `json:"path"`
		}
		if err := json.Unmarshal(cfg.File, &nested); err != nil {
			return "", fmt.Errorf("decode log_file settings: %w", err)
		}
		cfg.Enabled, cfg.Path = nested.Enable, nested.Path
	}
	if !cfg.Enabled {
		return "", fmt.Errorf("AstrBot file logging is disabled")
	}
	path := cfg.Path
	if path == "" {
		path = filepath.Join("logs", "astrbot.log")
	}
	if filepath.IsAbs(path) {
		path, err = filepath.Rel(root.Name(), path)
		if err != nil {
			return "", fmt.Errorf("log file must be inside the AstrBot data directory")
		}
	}
	if !filepath.IsLocal(path) {
		return "", fmt.Errorf("log file must be inside the AstrBot data directory")
	}
	return filepath.Clean(path), nil
}

func openRegular(dir *os.Root, name string) (*os.File, fs.FileInfo, error) {
	info, err := dir.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s is not a regular file", name)
	}
	f, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	opened, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if !os.SameFile(info, opened) {
		f.Close()
		return nil, nil, fmt.Errorf("%s changed during the query; retry", name)
	}
	return f, opened, nil
}

func readLogDirectory(ctx context.Context, dir *os.Root) ([]fs.DirEntry, error) {
	f, err := dir.Open(".")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var entries []fs.DirEntry
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		batch, err := f.ReadDir(128)
		if err != nil && err != io.EOF {
			return nil, err
		}
		if len(entries)+len(batch) > maxLogDirEntries {
			return nil, fmt.Errorf("log directory exceeds the scan limit of %d directory entries; no log contents were read", maxLogDirEntries)
		}
		entries = append(entries, batch...)
		if err == io.EOF {
			return entries, nil
		}
	}
}

func logFiles(ctx context.Context, dir *os.Root, base string) ([]string, error) {
	entries, err := readLogDirectory(ctx, dir)
	if err != nil {
		return nil, err
	}
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	rotation := regexp.MustCompile(`^` + regexp.QuoteMeta(stem) + `\.([0-9]{4}-[0-9]{2}-[0-9]{2}_[0-9]{2}-[0-9]{2}-[0-9]{2}_[0-9]{6})(?:\.([0-9]+))?` + regexp.QuoteMeta(ext) + `$`)
	type archive struct {
		name, stamp string
		seq         int
	}
	var older []archive
	active := false
	for _, e := range entries {
		name := e.Name()
		if name == base {
			active = true
			continue
		}
		m := rotation.FindStringSubmatch(name)
		if m == nil {
			continue
		}
		seq := 1
		if m[2] != "" {
			seq, err = strconv.Atoi(m[2])
			if err != nil {
				return nil, fmt.Errorf("invalid rotation number for %s", name)
			}
		}
		older = append(older, archive{name, m[1], seq})
	}
	sort.Slice(older, func(i, j int) bool {
		if older[i].stamp != older[j].stamp {
			return older[i].stamp < older[j].stamp
		}
		return older[i].seq < older[j].seq
	})
	files := make([]string, 0, len(older)+1)
	for _, a := range older {
		files = append(files, a.name)
	}
	if active {
		files = append(files, base)
	}
	if len(files) > maxScanFiles {
		return nil, fmt.Errorf("%d retained log files exceed the scan limit of %d files; no log contents were read", len(files), maxScanFiles)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no retained AstrBot log files for %s", base)
	}
	return files, nil
}

func scanFile(ctx context.Context, input io.Reader, loc *time.Location, q FileQuery, c *collector, res *FileResult) error {
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 64<<10), maxRecordBytes)
	var current Entry
	var message strings.Builder
	var seen, keep bool
	flush := func() {
		if keep {
			current.Message = message.String()
			c.add(current)
		}
		message.Reset()
	}
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		line := scanner.Text()
		m := fileHeader.FindStringSubmatchIndex(line)
		if m != nil {
			flush()
			seen = true
			t, err := time.ParseInLocation("2006-01-02 15:04:05.000", line[m[2]:m[3]], loc)
			if err != nil {
				return fmt.Errorf("invalid log timestamp: %w", err)
			}
			res.Scanned++
			keep = (q.Since == nil || !t.Before(*q.Since)) && (q.Before == nil || t.Before(*q.Before))
			if keep {
				res.Window++
				level := line[m[4]:m[5]]
				if full := fileLevels[level]; full != "" {
					level = full
				}
				current = Entry{Level: level, Time: t.Format(time.RFC3339Nano), Type: "file"}
				if q.Options.View != "raw" {
					line = line[m[3]+2:]
				}
				message.WriteString(line)
			}
		} else if keep {
			if message.Len()+len(line)+1 > maxRecordBytes {
				return fmt.Errorf("log record exceeds %d bytes", maxRecordBytes)
			}
			message.WriteByte('\n')
			message.WriteString(line)
		} else if !seen && strings.TrimSpace(line) != "" {
			return fmt.Errorf("unrecognized AstrBot log header")
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	flush()
	return nil
}
