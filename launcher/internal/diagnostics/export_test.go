package diagnostics

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func readTestArchive(t *testing.T, path string) (map[string][]byte, ExportReport) {
	t.Helper()
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	files := make(map[string][]byte)
	var report ExportReport
	for _, entry := range zr.File {
		if strings.Contains(entry.Name, "..") || strings.HasPrefix(entry.Name, "/") || strings.Contains(entry.Name, "\\") {
			t.Fatalf("unsafe ZIP entry: %s", entry.Name)
		}
		r, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(r)
		closeErr := r.Close()
		if err != nil || closeErr != nil {
			t.Fatalf("ZIP read: %v, %v", err, closeErr)
		}
		files[entry.Name] = data
	}
	if err := json.Unmarshal(files["export-report.json"], &report); err != nil {
		t.Fatal(err)
	}
	return files, report
}

func TestExportIncludesHistoryAndOnlyDiagnosticFiles(t *testing.T) {
	s, root := newTestSession(t)
	if err := s.AppendLog("Fatal signal 11 email=alice@example.com token=private"); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish("crash", nil); err != nil {
		t.Fatal(err)
	}
	current, err := New(root, map[string]string{"package": "com.test.game"})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"game.apk", "save.dat", "private.key", "arbitrary.txt"} {
		if err := os.WriteFile(filepath.Join(s.Dir, name), []byte("NEVER_EXPORT_ME"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	path, err := Export(root, filepath.Join(t.TempDir(), "bundle.zip"))
	if err != nil {
		t.Fatal(err)
	}
	files, report := readTestArchive(t, path)
	if report.Incomplete || report.RunsConsidered != 2 || report.FilesExcluded != 4 {
		t.Fatalf("bad report: %+v", report)
	}
	for _, id := range []string{s.ID, current.ID} {
		if _, ok := files[id+"/session.json"]; !ok {
			t.Fatalf("run missing: %s", id)
		}
	}
	for name, data := range files {
		if bytes.Contains(data, []byte("NEVER_EXPORT_ME")) || bytes.Contains(data, []byte("alice@example.com")) || bytes.Contains(data, []byte("token=private")) {
			t.Fatalf("unsafe exported file: %s", name)
		}
	}
	before := readTestFile(t, path)
	if _, err := Export(root, path); err == nil {
		t.Fatal("existing destination overwritten")
	}
	if !bytes.Equal(before, readTestFile(t, path)) {
		t.Fatal("existing ZIP changed")
	}
}

func TestExportLimitsAreExplicitAndZIPRemainsUsable(t *testing.T) {
	s, root := newTestSession(t)
	if err := s.AppendLog(strings.Repeat("x", 48000)); err != nil {
		t.Fatal(err)
	}
	path, err := exportWithLimits(root, filepath.Join(t.TempDir(), "limited.zip"), 64<<10, maxExportFiles)
	var limitErr *ExportLimitError
	if path == "" || !errors.As(err, &limitErr) || !errors.Is(err, ErrExportLimit) {
		t.Fatalf("expected usable limited ZIP: %q %v", path, err)
	}
	files, report := readTestArchive(t, path)
	if !report.Incomplete || !report.LimitReached || report.IssueCount == 0 {
		t.Fatalf("omission not reported: %+v", report)
	}
	if _, ok := files[s.ID+"/logcat.log"]; ok {
		t.Fatal("oversized data included")
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() > 64<<10 {
		t.Fatalf("ZIP exceeds configured limit: %v %v", info, err)
	}
	path, err = exportWithLimits(root, filepath.Join(t.TempDir(), "files.zip"), MaxExportBytes, 1)
	if !errors.Is(err, ErrExportLimit) {
		t.Fatalf("file count limit: %v", err)
	}
	_, report = readTestArchive(t, path)
	if report.FilesIncluded != 1 || !report.LimitReached {
		t.Fatalf("file count not bounded: %+v", report)
	}
}

func TestOversizedAndBinaryDiagnosticFilesAreReported(t *testing.T) {
	s, root := newTestSession(t)
	if err := os.WriteFile(filepath.Join(s.Dir, "logcat.log"), []byte{'P', 'K', 0, 1}, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "logcat.1.log"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(filepath.Join(s.Dir, "logcat.1.log"), MaxLogBytes+1); err != nil {
		t.Fatal(err)
	}
	path, err := Export(root, filepath.Join(t.TempDir(), "invalid.zip"))
	if !errors.Is(err, ErrExportLimit) || path == "" {
		t.Fatalf("oversize: %q %v", path, err)
	}
	files, report := readTestArchive(t, path)
	if report.IssueCount != 2 || !report.Incomplete {
		t.Fatalf("omissions not reported: %+v", report)
	}
	if _, ok := files[s.ID+"/logcat.log"]; ok {
		t.Fatal("binary file included")
	}
}

func TestConcurrentAppendAndExportProducesCompleteRecords(t *testing.T) {
	s, root := newTestSession(t)
	errorsCh := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 60; i++ {
			if err := s.Record("tick", map[string]int{"sequence": i}); err != nil {
				errorsCh <- err
				return
			}
			if err := s.AppendLog(fmt.Sprintf("12-03 18:20:00.123 123 123 I Game: frame %d", i)); err != nil {
				errorsCh <- err
				return
			}
		}
	}()
	for i := 0; i < 5; i++ {
		path, err := Export(root, filepath.Join(t.TempDir(), fmt.Sprintf("snapshot-%d.zip", i)))
		if err != nil {
			t.Fatal(err)
		}
		files, _ := readTestArchive(t, path)
		for _, line := range bytes.Split(bytes.TrimSpace(files[s.ID+"/events.jsonl"]), []byte{'\n'}) {
			if !json.Valid(line) {
				t.Fatalf("torn event during export: %q", line)
			}
		}
	}
	wg.Wait()
	close(errorsCh)
	for err := range errorsCh {
		t.Fatal(err)
	}
}

func TestConcurrentRotationAndExportRetainsWholeRotation(t *testing.T) {
	s, root := newTestSession(t)
	old := bytes.Repeat([]byte("old-frame\n"), int(MaxLogBytes/10))
	if err := os.WriteFile(filepath.Join(s.Dir, "logcat.log"), old, 0600); err != nil {
		t.Fatal(err)
	}
	wrote := make(chan error, 1)
	go func() { wrote <- s.AppendLog("new frame long enough to rotate the full file") }()
	path, err := Export(root, filepath.Join(t.TempDir(), "rotation.zip"))
	if err != nil {
		t.Fatal(err)
	}
	if err := <-wrote; err != nil {
		t.Fatal(err)
	}
	files, _ := readTestArchive(t, path)
	current := files[s.ID+"/logcat.log"]
	rotated, hasRotation := files[s.ID+"/logcat.1.log"]
	if hasRotation {
		if !bytes.Equal(rotated, old) || !bytes.HasPrefix(current, []byte("new frame")) {
			t.Fatal("export mixed pre/post-rotation data")
		}
	} else if !bytes.Equal(current, old) {
		t.Fatal("pre-rotation snapshot was incomplete")
	}
}

func TestExportDoesNotOverwriteAndRedactsHistoricalText(t *testing.T) {
	s, root := newTestSession(t)
	if err := os.WriteFile(filepath.Join(s.Dir, "logcat.log"), []byte(`{"token":"OLD_SECRET"} /home/olduser/log alice@example.com`), 0600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "existing.zip")
	if err := os.WriteFile(dest, []byte("keep this file"), 0600); err != nil {
		t.Fatal(err)
	}
	if path, err := Export(root, dest); path != "" || err == nil {
		t.Fatalf("overwrote destination: %q %v", path, err)
	}
	if string(readTestFile(t, dest)) != "keep this file" {
		t.Fatal("existing destination was changed")
	}
	path, err := Export(root, filepath.Join(t.TempDir(), "historical.zip"))
	if err != nil {
		t.Fatal(err)
	}
	files, _ := readTestArchive(t, path)
	for _, secret := range []string{"OLD_SECRET", "olduser", "alice@example.com"} {
		if bytes.Contains(files[s.ID+"/logcat.log"], []byte(secret)) {
			t.Fatalf("historical secret exported: %s", secret)
		}
	}
}

func TestSymlinksAreNeverFollowed(t *testing.T) {
	if err := os.Symlink(t.TempDir(), filepath.Join(t.TempDir(), "probe")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	t.Run("root and destination", func(t *testing.T) {
		_, root := newTestSession(t)
		alias := filepath.Join(t.TempDir(), "root-link")
		if err := os.Symlink(root, alias); err != nil {
			t.Fatal(err)
		}
		if _, err := New(alias, nil); !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("followed root symlink: %v", err)
		}
		if _, err := Export(alias, ""); !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("export followed root: %v", err)
		}
		if _, err := Export(root, filepath.Join(alias, "out.zip")); !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("followed destination parent: %v", err)
		}
	})
	t.Run("log file", func(t *testing.T) {
		s, root := newTestSession(t)
		outside := filepath.Join(t.TempDir(), "secret.log")
		if err := os.WriteFile(outside, []byte("OUTSIDE_SECRET"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(s.Dir, "logcat.log")); err != nil {
			t.Fatal(err)
		}
		if err := s.AppendLog("overwrite"); !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("followed log symlink: %v", err)
		}
		path, err := Export(root, filepath.Join(t.TempDir(), "safe.zip"))
		var incomplete *ExportIncompleteError
		if path == "" || !errors.As(err, &incomplete) {
			t.Fatalf("unsafe log not reported: %q %v", path, err)
		}
		files, _ := readTestArchive(t, path)
		for name, data := range files {
			if bytes.Contains(data, []byte("OUTSIDE_SECRET")) {
				t.Fatalf("secret included in %s", name)
			}
		}
		if string(readTestFile(t, outside)) != "OUTSIDE_SECRET" {
			t.Fatal("outside log modified")
		}
	})
	t.Run("events and metadata", func(t *testing.T) {
		s, _ := newTestSession(t)
		outside := filepath.Join(t.TempDir(), "secret")
		if err := os.WriteFile(outside, []byte("PRIVATE"), 0600); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"events.jsonl", "session.json"} {
			if err := os.Remove(filepath.Join(s.Dir, name)); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, filepath.Join(s.Dir, name)); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.Record("unsafe", nil); !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("followed event link: %v", err)
		}
		if err := s.UpdateMeta(nil); !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("followed metadata link: %v", err)
		}
		if string(readTestFile(t, outside)) != "PRIVATE" {
			t.Fatal("outside file modified")
		}
	})
	t.Run("run directory", func(t *testing.T) {
		s, root := newTestSession(t)
		moved := filepath.Join(t.TempDir(), "moved")
		if err := os.Rename(s.Dir, moved); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(moved, s.Dir); err != nil {
			t.Fatal(err)
		}
		if err := s.Record("unsafe", nil); !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("followed run directory: %v", err)
		}
		path, err := Export(root, filepath.Join(t.TempDir(), "safe.zip"))
		var incomplete *ExportIncompleteError
		if path == "" || !errors.As(err, &incomplete) {
			t.Fatalf("unsafe run not reported: %q %v", path, err)
		}
		files, report := readTestArchive(t, path)
		if len(files) != 1 || report.IssueCount != 1 {
			t.Fatalf("symlink run included: %+v", report)
		}
	})
}

func TestExportRejectsUnrecognizedRunMarker(t *testing.T) {
	s, root := newTestSession(t)
	if err := os.WriteFile(filepath.Join(s.Dir, "session.json"), []byte(`{"schema":1,"id":"../other","metadata":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	path, err := Export(root, filepath.Join(t.TempDir(), "invalid-run.zip"))
	var incomplete *ExportIncompleteError
	if path == "" || !errors.As(err, &incomplete) {
		t.Fatalf("invalid run not reported: %q %v", path, err)
	}
	files, _ := readTestArchive(t, path)
	if len(files) != 1 {
		t.Fatal("unrecognized run data included")
	}
}
