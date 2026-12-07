// Package diagnostics stores bounded, redacted launcher diagnostics. It only
// records information that the launcher or Android actually emits; it cannot
// recover errors hidden by an APK's disabled internal logging functions.
package diagnostics

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	MaxLogBytes      int64 = 8 << 20
	MaxLogFiles            = 4
	MaxEventsBytes   int64 = 4 << 20
	MaxLineBytes           = 64 << 10
	MaxMetadataBytes       = 256 << 10
	MaxExportBytes   int64 = 128 << 20

	logSyncBytes    int64 = 64 << 10
	logSyncInterval       = 250 * time.Millisecond
)

var (
	ErrSessionFinished = errors.New("diagnostic session is already finished")
	ErrEventsLimit     = errors.New("diagnostic event limit reached; subsequent events were omitted")
	ErrLineTruncated   = errors.New("diagnostic line exceeded the size limit and was truncated")
	ErrMetadataLimit   = errors.New("diagnostic metadata exceeds 256 KiB")
	ErrUnsafePath      = errors.New("diagnostic path contains a symlink or a non-regular file")
	ErrExportLimit     = errors.New("diagnostic export exceeded its size or file-count limit")
)

// ID and Dir are immutable after New returns. Callers must not modify them.
// The methods are safe to call concurrently. Metadata/events are synced on
// every write; logcat lines use a persistent handle with periodic sync and a
// final sync on rotation or Finish.
type Session struct {
	ID              string
	Dir             string
	mu              *sync.Mutex
	id              string
	dir             string
	meta            sessionMetadata
	finished        bool
	eventsLimited   bool
	privateKeyBlock bool
	logFile         *os.File
	logSize         int64
	logDirtyBytes   int64
	logLastSync     time.Time
}

type sessionMetadata struct {
	Schema     int             `json:"schema"`
	ID         string          `json:"id"`
	StartedAt  time.Time       `json:"started_at"`
	UpdatedAt  time.Time       `json:"updated_at"`
	FinishedAt *time.Time      `json:"finished_at,omitempty"`
	Result     string          `json:"result,omitempty"`
	Metadata   json.RawMessage `json:"metadata"`
	Details    json.RawMessage `json:"details,omitempty"`
}

type eventRecord struct {
	Time    time.Time       `json:"time"`
	Event   string          `json:"event"`
	Details json.RawMessage `json:"details,omitempty"`
}

var directoryLocks sync.Map

func directoryLock(dir string) *sync.Mutex {
	if runtime.GOOS == "windows" {
		dir = strings.ToLower(filepath.Clean(dir))
	}
	v, _ := directoryLocks.LoadOrStore(dir, &sync.Mutex{})
	return v.(*sync.Mutex)
}

// New creates one run below root. It never removes previous run directories.
func New(root string, metadata any) (*Session, error) {
	raw, err := marshalRedacted(metadata)
	if err != nil {
		return nil, fmt.Errorf("encode diagnostic metadata: %w", err)
	}
	if len(raw) > MaxMetadataBytes {
		return nil, ErrMetadataLimit
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if err := makeSecureDir(root); err != nil {
		return nil, err
	}
	var nonce [6]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	id := "run-" + now.Format("20060102T150405.000000000Z") + "-" + hex.EncodeToString(nonce[:])
	dir := filepath.Join(root, id)
	if err := os.Mkdir(dir, 0700); err != nil {
		return nil, err
	}
	s := &Session{ID: id, Dir: dir, id: id, dir: dir, mu: directoryLock(dir), meta: sessionMetadata{
		Schema: 1, ID: id, StartedAt: now, UpdatedAt: now, Metadata: raw,
	}}
	if err := s.saveMetaLocked(s.meta); err != nil {
		return nil, err
	}
	if err := s.Record("session_started", nil); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Session) Record(event string, details any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.finished {
		return ErrSessionFinished
	}
	return s.recordLocked(event, details)
}

func (s *Session) recordLocked(event string, details any) error {
	if strings.TrimSpace(event) == "" {
		return errors.New("diagnostic event name is empty")
	}
	if s.eventsLimited {
		return ErrEventsLimit
	}
	raw, err := marshalRedacted(details)
	if err != nil {
		return fmt.Errorf("encode diagnostic event: %w", err)
	}
	truncated := len(raw) > MaxLineBytes/2 || len(event) > 512
	if len(raw) > MaxLineBytes/2 {
		raw, _ = json.Marshal(map[string]any{"truncated": true, "original_json_bytes": len(raw), "preview": truncateUTF8(string(raw), 8192)})
	}
	event = truncateUTF8(Redact(event), 512)
	line, err := json.Marshal(eventRecord{Time: time.Now().UTC(), Event: event, Details: raw})
	if err != nil {
		return err
	}
	line = append(line, '\n')
	path := filepath.Join(s.dir, "events.jsonl")
	f, info, err := openSafeAppend(path)
	if err != nil {
		return err
	}
	if info.Size()+int64(len(line)) > MaxEventsBytes-1024 {
		marker, _ := json.Marshal(eventRecord{Time: time.Now().UTC(), Event: "events_limit_reached", Details: json.RawMessage(`{"limit_bytes":4194304,"subsequent_events_omitted":true}`)})
		marker = append(marker, '\n')
		if info.Size()+int64(len(marker)) <= MaxEventsBytes {
			err = writeSyncClose(f, marker)
		} else {
			err = f.Close()
		}
		if err != nil {
			return err
		}
		s.eventsLimited = true
		return ErrEventsLimit
	}
	if err := writeSyncClose(f, line); err != nil {
		return err
	}
	if truncated {
		return ErrLineTruncated
	}
	return nil
}

func (s *Session) closeLogLocked(syncFile bool) error {
	if s.logFile == nil {
		return nil
	}
	f := s.logFile
	s.logFile = nil
	s.logSize = 0
	s.logDirtyBytes = 0
	var syncErr error
	if syncFile {
		syncErr = f.Sync()
	}
	closeErr := f.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

// AppendLog accepts an Android line already selected by LogcatFilter.Allow.
// It redacts the line and writes through a persistent handle with periodic
// sync (or on rotation/Finish), rotating four files of at most 8 MiB each.
func (s *Session) AppendLog(line string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.finished {
		return ErrSessionFinished
	}
	if strings.Contains(line, "-----BEGIN ") && strings.Contains(line, "PRIVATE KEY-----") {
		s.privateKeyBlock = true
	}
	if s.privateKeyBlock {
		if strings.Contains(line, "-----END ") && strings.Contains(line, "PRIVATE KEY-----") {
			s.privateKeyBlock = false
		}
		line = "[REDACTED_PRIVATE_KEY]"
	}
	line = strings.TrimRight(Redact(line), "\r\n")
	truncated := len(line)+1 > MaxLineBytes
	if truncated {
		line = truncateUTF8(line, MaxLineBytes-64) + " [diagnostics: line truncated]"
	}
	data := []byte(line + "\n")
	path := filepath.Join(s.dir, "logcat.log")
	if s.logFile == nil {
		if err := checkNoSymlink(s.dir, false); err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if err == nil {
			if !info.Mode().IsRegular() {
				return fmt.Errorf("%w: %s", ErrUnsafePath, path)
			}
			if info.Size()+int64(len(data)) > MaxLogBytes {
				if err := s.rotateLogLocked(); err != nil {
					return err
				}
			}
		}
		f, openedInfo, err := openSafeAppend(path)
		if err != nil {
			return err
		}
		s.logFile = f
		s.logSize = openedInfo.Size()
		s.logDirtyBytes = 0
		s.logLastSync = time.Now()
	} else if s.logSize+int64(len(data)) > MaxLogBytes {
		if err := s.closeLogLocked(true); err != nil {
			return err
		}
		if err := checkNoSymlink(s.dir, false); err != nil {
			return err
		}
		if err := s.rotateLogLocked(); err != nil {
			return err
		}
		f, openedInfo, err := openSafeAppend(path)
		if err != nil {
			return err
		}
		s.logFile = f
		s.logSize = openedInfo.Size()
		s.logDirtyBytes = 0
		s.logLastSync = time.Now()
	}
	n, err := s.logFile.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if err != nil {
		_ = s.closeLogLocked(false)
		return err
	}
	s.logSize += int64(n)
	s.logDirtyBytes += int64(n)
	if s.logDirtyBytes >= logSyncBytes || time.Since(s.logLastSync) >= logSyncInterval {
		if err := s.logFile.Sync(); err != nil {
			_ = s.closeLogLocked(false)
			return err
		}
		s.logDirtyBytes = 0
		s.logLastSync = time.Now()
	}
	if truncated {
		return ErrLineTruncated
	}
	return nil
}

func logName(index int) string {
	if index == 0 {
		return "logcat.log"
	}
	return fmt.Sprintf("logcat.%d.log", index)
}

func (s *Session) rotateLogLocked() error {
	for i := 0; i < MaxLogFiles; i++ {
		p := filepath.Join(s.dir, logName(i))
		info, err := os.Lstat(p)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%w: %s", ErrUnsafePath, p)
		}
	}
	last := filepath.Join(s.dir, logName(MaxLogFiles-1))
	if err := os.Remove(last); err != nil && !os.IsNotExist(err) {
		return err
	}
	for i := MaxLogFiles - 2; i >= 0; i-- {
		if err := os.Rename(filepath.Join(s.dir, logName(i)), filepath.Join(s.dir, logName(i+1))); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// UpdateMeta replaces metadata, preserving the run ID, timestamps and result.
func (s *Session) UpdateMeta(metadata any) error {
	raw, err := marshalRedacted(metadata)
	if err != nil {
		return err
	}
	if len(raw) > MaxMetadataBytes {
		return ErrMetadataLimit
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.finished {
		return ErrSessionFinished
	}
	next := s.meta
	next.Metadata, next.UpdatedAt = raw, time.Now().UTC()
	if err := s.saveMetaLocked(next); err != nil {
		return err
	}
	s.meta = next
	return nil
}

// Finish records the outcome even when events.jsonl has reached its limit.
// It is idempotent after a successful finish. Call it after log readers stop.
func (s *Session) Finish(result string, details any) error {
	raw, err := marshalRedacted(details)
	if err != nil {
		return err
	}
	if len(raw) > MaxMetadataBytes {
		return ErrMetadataLimit
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.finished {
		return nil
	}
	logCloseErr := s.closeLogLocked(true)
	eventErr := s.recordLocked("session_finished", map[string]any{"result": result, "details": json.RawMessage(raw)})
	now := time.Now().UTC()
	next := s.meta
	next.Result, next.Details, next.FinishedAt, next.UpdatedAt = truncateUTF8(Redact(result), 512), raw, &now, now
	if err := s.saveMetaLocked(next); err != nil {
		return err
	}
	s.meta, s.finished = next, true
	if eventErr != nil {
		return eventErr
	}
	return logCloseErr
}

func (s *Session) saveMetaLocked(meta sessionMetadata) error {
	data, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	return atomicWrite(filepath.Join(s.dir, "session.json"), append(data, '\n'))
}
