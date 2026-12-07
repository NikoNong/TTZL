package diagnostics

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func newTestSession(t *testing.T) (*Session, string) {
	t.Helper()
	root := t.TempDir()
	s, err := New(root, map[string]any{"package": "com.test.game"})
	if err != nil {
		t.Fatal(err)
	}
	return s, root
}

func readTestFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestSessionWritesRedactsAndFinishes(t *testing.T) {
	s, root := newTestSession(t)
	if !runNamePattern.MatchString(s.ID) || s.Dir != filepath.Join(root, s.ID) {
		t.Fatalf("invalid session identity: %#v", s)
	}
	details := map[string]any{"access_token": "secret-token-value", "email": "alice@example.org", "path": `C:\Users\Alice\game\launcher.exe`, "msg": "Bearer abcdef.secret /home/alice/game"}
	if err := s.Record("install", details); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendLog("12-03 18:20:00.000 321 321 E Game: token=secret-log-value alice@example.org /Users/alice/games"); err != nil {
		t.Fatal(err)
	}
	// A successful call makes complete JSON immediately observable on disk.
	events := readTestFile(t, filepath.Join(s.Dir, "events.jsonl"))
	for _, line := range bytes.Split(bytes.TrimSpace(events), []byte{'\n'}) {
		if !json.Valid(line) {
			t.Fatalf("partial JSON line: %q", line)
		}
	}
	for _, secret := range []string{"secret-token-value", "alice@example.org", `Users\\Alice`, "/home/alice", "abcdef.secret"} {
		if bytes.Contains(events, []byte(secret)) {
			t.Errorf("secret remained: %q", secret)
		}
	}
	if err := s.UpdateMeta(map[string]any{"device": "emulator-5554", "password": "hide-me"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish("crash", map[string]any{"exit_code": 1}); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish("changed", nil); err != nil {
		t.Fatal(err)
	}
	var meta sessionMetadata
	if err := json.Unmarshal(readTestFile(t, filepath.Join(s.Dir, "session.json")), &meta); err != nil {
		t.Fatal(err)
	}
	if meta.ID != s.ID || meta.Result != "crash" || meta.FinishedAt == nil {
		t.Fatalf("incorrect metadata: %+v", meta)
	}
	if bytes.Contains(meta.Metadata, []byte("hide-me")) {
		t.Fatal("metadata password not redacted")
	}
	if err := s.Record("late", nil); !errors.Is(err, ErrSessionFinished) {
		t.Fatalf("late record error: %v", err)
	}
	if err := s.AppendLog("late"); !errors.Is(err, ErrSessionFinished) {
		t.Fatalf("late log error: %v", err)
	}
	other, err := New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.ID == other.ID {
		t.Fatal("session identity reused")
	}
	if _, err := os.Stat(s.Dir); err != nil {
		t.Fatal("previous run was removed", err)
	}
}

func TestRotationBoundAndLongLine(t *testing.T) {
	s, _ := newTestSession(t)
	for i := 0; i < MaxLogFiles; i++ {
		path := filepath.Join(s.Dir, logName(i))
		if err := os.WriteFile(path, []byte(fmt.Sprintf("old-%d\n", i)), 0600); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if err := os.Truncate(path, MaxLogBytes); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := s.AppendLog("new"); err != nil {
		t.Fatal(err)
	}
	if got := string(readTestFile(t, filepath.Join(s.Dir, "logcat.log"))); got != "new\n" {
		t.Fatalf("new file: %q", got)
	}
	if got := string(readTestFile(t, filepath.Join(s.Dir, "logcat.3.log"))); got != "old-2\n" {
		t.Fatalf("incorrect oldest rotation: %q", got)
	}
	if err := s.AppendLog(strings.Repeat("漢", MaxLineBytes)); !errors.Is(err, ErrLineTruncated) {
		t.Fatalf("large line: %v", err)
	}
	data := readTestFile(t, filepath.Join(s.Dir, "logcat.log"))
	if len(data) > MaxLineBytes+4 || !strings.Contains(string(data), "line truncated") {
		t.Fatalf("line limit not enforced: %d", len(data))
	}
	for i := 0; i < MaxLogFiles; i++ {
		info, err := os.Stat(filepath.Join(s.Dir, logName(i)))
		if err != nil || info.Size() > MaxLogBytes {
			t.Fatalf("rotation size: %v, %v", info, err)
		}
	}
	if _, err := os.Stat(filepath.Join(s.Dir, "logcat.4.log")); !os.IsNotExist(err) {
		t.Fatal("unexpected fifth log")
	}
}

func TestEventLimitHasSingleMarkerAndFinishMetadata(t *testing.T) {
	s, _ := newTestSession(t)
	line := append([]byte(`{"event":"fixture","details":"`), []byte(strings.Repeat("x", 4096))...)
	line = append(line, []byte("\"}\n")...)
	data := bytes.Repeat(line, int((MaxEventsBytes-2048)/int64(len(line))))
	if err := os.WriteFile(filepath.Join(s.Dir, "events.jsonl"), data, 0600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := s.Record("overflow", strings.Repeat("y", 16000)); !errors.Is(err, ErrEventsLimit) {
			t.Fatalf("limit: %v", err)
		}
	}
	if err := s.Finish("crash", map[string]int{"code": 7}); !errors.Is(err, ErrEventsLimit) {
		t.Fatalf("finish limit: %v", err)
	}
	data = readTestFile(t, filepath.Join(s.Dir, "events.jsonl"))
	if int64(len(data)) > MaxEventsBytes || bytes.Count(data, []byte("events_limit_reached")) != 1 {
		t.Fatal("missing/duplicate event limit marker")
	}
	var meta sessionMetadata
	if err := json.Unmarshal(readTestFile(t, filepath.Join(s.Dir, "session.json")), &meta); err != nil || meta.Result != "crash" {
		t.Fatalf("finish lost after limit: %+v %v", meta, err)
	}
}

func TestEncodingAndFilesystemErrorsAreReturned(t *testing.T) {
	root := t.TempDir()
	if _, err := New(filepath.Join(root, "bad-json"), func() {}); err == nil {
		t.Fatal("accepted unencodable metadata")
	}
	s, _ := newTestSession(t)
	if err := s.Record("bad", func() {}); err == nil {
		t.Fatal("accepted unencodable event")
	}
	if err := s.UpdateMeta(strings.Repeat("a", MaxMetadataBytes)); !errors.Is(err, ErrMetadataLimit) {
		t.Fatalf("metadata limit: %v", err)
	}
	if err := os.Remove(filepath.Join(s.Dir, "events.jsonl")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(s.Dir, "events.jsonl"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.Record("unwritable", nil); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("non-regular file accepted: %v", err)
	}
	if runtime.GOOS == "linux" {
		f, err := os.OpenFile("/dev/full", os.O_WRONLY, 0600)
		if err == nil {
			if err := writeSyncClose(f, []byte("disk full")); err == nil {
				t.Fatal("ENOSPC was swallowed")
			}
		}
	}
}

func TestPrivateKeyBlocksNeverReachLogFiles(t *testing.T) {
	s, _ := newTestSession(t)
	for _, line := range []string{"normal before", "-----BEGIN RSA PRIVATE KEY-----", "KEY_BASE64_CONTENT", "-----END RSA PRIVATE KEY-----", "normal after"} {
		if err := s.AppendLog(line); err != nil {
			t.Fatal(err)
		}
	}
	data := readTestFile(t, filepath.Join(s.Dir, "logcat.log"))
	if bytes.Contains(data, []byte("KEY_BASE64_CONTENT")) || !bytes.Contains(data, []byte("normal after")) {
		t.Fatalf("key block redaction failed: %s", data)
	}
	if got := Redact("-----BEGIN OPENSSH PRIVATE KEY-----\nSECRET_DATA\n-----END OPENSSH PRIVATE KEY-----\ntrace"); strings.Contains(got, "SECRET_DATA") || !strings.Contains(got, "trace") {
		t.Fatalf("multiline key redaction failed: %s", got)
	}
}

func TestAppendLogBurstAndFinishClosesHandle(t *testing.T) {
	s, _ := newTestSession(t)
	for i := 0; i < 2000; i++ {
		if err := s.AppendLog(fmt.Sprintf("line-%04d payload", i)); err != nil {
			t.Fatal(err)
		}
	}
	data := readTestFile(t, filepath.Join(s.Dir, "logcat.log"))
	if !bytes.Contains(data, []byte("line-1999 payload\n")) {
		t.Fatalf("latest buffered line not observable before Finish")
	}
	if err := s.Finish("ok", nil); err != nil {
		t.Fatal(err)
	}
	if s.logFile != nil {
		t.Fatal("logFile handle remained open after Finish")
	}
}

