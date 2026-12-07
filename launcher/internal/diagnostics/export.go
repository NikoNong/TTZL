package diagnostics

import (
	"archive/zip"
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const maxExportFiles = 4096
const exportReserve int64 = 2 << 20 // ZIP headers plus a bounded JSON report.

var runNamePattern = regexp.MustCompile(`^run-\d{8}T\d{6}\.\d{9}Z-[a-f0-9]{12}$`)

type ExportIssue struct {
	RunID  string `json:"run_id,omitempty"`
	File   string `json:"file,omitempty"`
	Reason string `json:"reason"`
}

type ExportReport struct {
	Schema         int           `json:"schema"`
	CreatedAt      time.Time     `json:"created_at"`
	LimitBytes     int64         `json:"limit_bytes"`
	RawBytes       int64         `json:"raw_bytes"`
	RunsConsidered int           `json:"runs_considered"`
	FilesIncluded  int           `json:"files_included"`
	FilesExcluded  int           `json:"files_excluded"`
	Incomplete     bool          `json:"incomplete"`
	LimitReached   bool          `json:"limit_reached"`
	IssueCount     int           `json:"issue_count"`
	Issues         []ExportIssue `json:"issues"`
	Notes          []string      `json:"notes"`
}

// ExportLimitError means path still identifies a valid ZIP. Its report lists
// files that did not fit; use errors.Is(err, ErrExportLimit) to identify it.
type ExportLimitError struct{ Omitted int }

func (e *ExportLimitError) Error() string {
	return fmt.Sprintf("diagnostic ZIP created with omissions: export limit reached (%d issue(s)); see export-report.json", e.Omitted)
}
func (e *ExportLimitError) Unwrap() error { return ErrExportLimit }

// ExportIncompleteError also leaves a valid ZIP, with unreadable/unsafe files
// documented in export-report.json. It must be shown to the user.
type ExportIncompleteError struct{ Omitted int }

func (e *ExportIncompleteError) Error() string {
	return fmt.Sprintf("diagnostic ZIP created with omissions (%d issue(s)); see export-report.json", e.Omitted)
}

func (r *ExportReport) issue(run, file, reason string, limit bool) {
	r.Incomplete = true
	r.LimitReached = r.LimitReached || limit
	r.IssueCount++
	if len(r.Issues) < 1000 {
		r.Issues = append(r.Issues, ExportIssue{RunID: Redact(run), File: Redact(file), Reason: truncateUTF8(Redact(reason), 512)})
	}
}

// Export snapshots current and historical runs, newest first. It includes only
// session.json, events.jsonl and logcat*.log from recognized run directories.
// Every run is locked while it is read, so in-process writes and rotation cannot
// split records or mix rotations. APKs, saves and arbitrary files are excluded.
// No symlinks are followed. Historical text is redacted again at export time.
//
// dest may be a .zip pathname or a directory; an empty dest uses root/exports.
// Existing destination files are never overwritten. A nonempty returned path
// with ExportLimitError/ExportIncompleteError is a usable but incomplete ZIP.
func Export(root, dest string) (string, error) {
	return exportWithLimits(root, dest, MaxExportBytes, maxExportFiles)
}

func exportWithLimits(root, dest string, maxBytes int64, maxFiles int) (string, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	if err := checkNoSymlink(root, false); err != nil {
		return "", err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", err
	}
	path, err := exportDestination(root, dest)
	if err != nil {
		return "", err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".diagnostics-export-*.tmp")
	if err != nil {
		return "", err
	}
	defer os.Remove(temp.Name())
	defer temp.Close()
	zw := zip.NewWriter(temp)
	report := ExportReport{Schema: 1, CreatedAt: time.Now().UTC(), LimitBytes: maxBytes, Issues: []ExportIssue{}, Notes: []string{
		"Only recognized diagnostic run files are included. APKs, saves, arbitrary files and symlinks are excluded.",
		"Each run is a consistent snapshot of this launcher's writes. Different runs are captured in sequence; external writers are not coordinated.",
		"Common tokens, email addresses and user home paths are redacted. This is not a guarantee that all sensitive text is recognizable.",
		"Logcat retains at most four 8 MiB files per run. Events stop at 4 MiB with an explicit limit marker. Historical run directories are not automatically removed.",
		"An APK's disabled internal log functions produce no diagnostic information; this archive cannot reveal their hidden guard error codes.",
		"At most 1,000 individual export issues are listed; issue_count includes any additional issues.",
	}}
	// Reserve scales down in tests; production keeps 2 MiB for report/ZIP metadata.
	reserve := exportReserve
	if maxBytes < 4*reserve {
		reserve = maxBytes / 2
	}
	budget := maxBytes - reserve
	// Newest runs get priority if the history exceeds the export limit.
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() > entries[j].Name() })
	for _, entry := range entries {
		if !runNamePattern.MatchString(entry.Name()) {
			continue
		}
		report.RunsConsidered++
		runDir := filepath.Join(root, entry.Name())
		lock := directoryLock(runDir)
		lock.Lock()
		err = exportRun(zw, runDir, entry.Name(), &report, budget, maxFiles)
		lock.Unlock()
		if err != nil {
			zw.Close()
			return "", err
		}
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		zw.Close()
		return "", err
	}
	w, err := zw.Create("export-report.json")
	if err != nil {
		zw.Close()
		return "", err
	}
	if _, err = w.Write(append(data, '\n')); err != nil {
		zw.Close()
		return "", err
	}
	if err := zw.Close(); err != nil {
		return "", err
	}
	if err := temp.Sync(); err != nil {
		return "", err
	}
	info, err := temp.Stat()
	if err != nil {
		return "", err
	}
	if info.Size() > maxBytes {
		return "", fmt.Errorf("%w: completed archive would be %d bytes, maximum is %d", ErrExportLimit, info.Size(), maxBytes)
	}
	if _, err := temp.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	if err := checkNoSymlink(filepath.Dir(path), false); err != nil {
		return "", err
	}
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	_, copyErr := io.Copy(out, temp)
	if copyErr == nil {
		copyErr = out.Sync()
	}
	closeErr := out.Close()
	if copyErr == nil {
		copyErr = closeErr
	}
	if copyErr != nil {
		os.Remove(path)
		return "", copyErr
	}
	if report.LimitReached {
		return path, &ExportLimitError{Omitted: report.IssueCount}
	}
	if report.Incomplete {
		return path, &ExportIncompleteError{Omitted: report.IssueCount}
	}
	return path, nil
}

func exportDestination(root, dest string) (string, error) {
	if dest == "" {
		dest = filepath.Join(root, "exports")
	}
	dest, err := filepath.Abs(dest)
	if err != nil {
		return "", err
	}
	if err := checkNoSymlink(dest, true); err != nil {
		return "", err
	}
	info, statErr := os.Lstat(dest)
	isDir := statErr == nil && info.IsDir()
	if statErr != nil && !os.IsNotExist(statErr) {
		return "", statErr
	}
	if isDir || os.IsNotExist(statErr) && !strings.EqualFold(filepath.Ext(dest), ".zip") {
		if err := makeSecureDir(dest); err != nil {
			return "", err
		}
		dest = filepath.Join(dest, "ttzl-diagnostics-"+time.Now().UTC().Format("20060102T150405.000000000Z")+".zip")
	} else if statErr == nil {
		return "", fmt.Errorf("diagnostic export destination already exists: %s", dest)
	}
	if err := makeSecureDir(filepath.Dir(dest)); err != nil {
		return "", err
	}
	return dest, nil
}

func exportRun(zw *zip.Writer, dir, runID string, report *ExportReport, budget int64, maxFiles int) error {
	if err := checkNoSymlink(dir, false); err != nil {
		report.issue(runID, "", err.Error(), false)
		return nil
	}
	info, err := os.Lstat(dir)
	if err != nil {
		report.issue(runID, "", err.Error(), false)
		return nil
	}
	if !info.IsDir() {
		report.issue(runID, "", "run entry is not a directory", false)
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		report.issue(runID, "", err.Error(), false)
		return nil
	}
	allowed := map[string]int64{"session.json": 2*MaxMetadataBytes + 8192, "events.jsonl": MaxEventsBytes}
	order := []string{"session.json", "events.jsonl"}
	for i := 0; i < MaxLogFiles; i++ {
		allowed[logName(i)] = MaxLogBytes
		order = append(order, logName(i))
	}
	exists := make(map[string]bool)
	for _, entry := range entries {
		if _, ok := allowed[entry.Name()]; !ok {
			report.FilesExcluded++
			continue
		}
		exists[entry.Name()] = true
	}
	if !exists["session.json"] {
		report.issue(runID, "session.json", "missing run metadata; run omitted", false)
		return nil
	}
	// Validate the marker before admitting any file from this directory.
	meta, _, err := readExportFile(filepath.Join(dir, "session.json"), allowed["session.json"])
	if err != nil {
		report.issue(runID, "session.json", err.Error(), errors.Is(err, ErrExportLimit))
		return nil
	}
	var marker struct {
		Schema int    `json:"schema"`
		ID     string `json:"id"`
	}
	if err := json.Unmarshal(meta, &marker); err != nil || marker.Schema != 1 || marker.ID != runID {
		report.issue(runID, "session.json", "invalid run metadata marker; run omitted", false)
		return nil
	}
	for _, name := range order {
		if !exists[name] {
			continue
		}
		if report.FilesIncluded >= maxFiles {
			report.issue(runID, name, "file-count limit reached; file omitted", true)
			continue
		}
		var data []byte
		if name == "session.json" {
			data = meta
		} else {
			data, _, err = readExportFile(filepath.Join(dir, name), allowed[name])
			if err != nil {
				report.issue(runID, name, err.Error(), errors.Is(err, ErrExportLimit))
				continue
			}
		}
		data, err = sanitizeExportFile(name, data)
		if err != nil {
			report.issue(runID, name, err.Error(), false)
			continue
		}
		if report.RawBytes+int64(len(data)) > budget {
			report.issue(runID, name, "archive byte budget exhausted; file omitted", true)
			continue
		}
		// runID and name come from strict allowlists; filepath separators are never used in ZIP names.
		w, err := zw.Create(runID + "/" + name)
		if err != nil {
			return err
		}
		if _, err := w.Write(data); err != nil {
			return err
		}
		report.RawBytes += int64(len(data))
		report.FilesIncluded++
	}
	return nil
}

func readExportFile(path string, limit int64) ([]byte, os.FileInfo, error) {
	f, info, err := openSafe(path, false)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	if info.Size() > limit {
		return nil, info, fmt.Errorf("%w: diagnostic file exceeds its %d-byte limit; omitted", ErrExportLimit, limit)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, info, err
	}
	if int64(len(data)) > limit {
		return nil, info, fmt.Errorf("%w: file grew beyond its size limit; omitted", ErrExportLimit)
	}
	after, err := f.Stat()
	if err != nil {
		return nil, info, err
	}
	if info.Size() != after.Size() || !info.ModTime().Equal(after.ModTime()) || int64(len(data)) != info.Size() {
		return nil, info, errors.New("file changed outside the session lock while exporting; omitted")
	}
	return data, info, nil
}

func sanitizeExportFile(name string, data []byte) ([]byte, error) {
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, errors.New("diagnostic file contains binary or invalid UTF-8 data; omitted")
	}
	if name == "session.json" {
		if !json.Valid(data) {
			return nil, errors.New("invalid metadata JSON; omitted")
		}
		raw, err := redactJSON(data)
		return append(raw, '\n'), err
	}
	if name == "events.jsonl" {
		var out bytes.Buffer
		scanner := bufio.NewScanner(bytes.NewReader(data))
		scanner.Buffer(make([]byte, 4096), MaxLineBytes+1)
		for scanner.Scan() {
			if len(bytes.TrimSpace(scanner.Bytes())) == 0 {
				continue
			}
			if !json.Valid(scanner.Bytes()) {
				return nil, errors.New("invalid event JSONL record; omitted")
			}
			raw, err := redactJSON(scanner.Bytes())
			if err != nil {
				return nil, err
			}
			out.Write(raw)
			out.WriteByte('\n')
		}
		if err := scanner.Err(); err != nil {
			return nil, fmt.Errorf("read event records: %w", err)
		}
		return out.Bytes(), nil
	}
	return []byte(Redact(string(data))), nil
}
