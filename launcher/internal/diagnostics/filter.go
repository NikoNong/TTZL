package diagnostics

import (
	"regexp"
	"strings"
	"sync"
)

var (
	threadtimePattern    = regexp.MustCompile(`^(?:\d{4}-)?\d{2}-\d{2}\s+\d{2}:\d{2}:\d{2}\.\d+\s+(\d+)\s+(\d+)\s+[VDIWEFAS]\s+([^:]+):\s?(.*)$`)
	epochPattern         = regexp.MustCompile(`^\d{9,}\.\d+\s+(\d+)\s+(\d+)\s+[VDIWEFAS]\s+([^:]+):\s?(.*)$`)
	briefPattern         = regexp.MustCompile(`^[VDIWEFAS]/([^\(]+)\(\s*(\d+)\):\s?(.*)$`)
	startProcessPattern  = regexp.MustCompile(`\bStart proc (\d+):([^/\s]+)`)
	processPattern       = regexp.MustCompile(`\bProcess:\s*([^,\s]+),\s*PID:\s*(\d+)`)
	nativeProcessPattern = regexp.MustCompile(`\bpid:\s*(\d+),.*>>>\s*([^\s]+)\s*<<<`)
	deadProcessPattern   = regexp.MustCompile(`\bProcess\s+([^\s]+)\s+\(pid\s+(\d+)\)\s+has died`)
	killProcessPattern   = regexp.MustCompile(`\bKilling\s+(\d+):([^/\s]+)`)
	amStartPattern       = regexp.MustCompile(`\[\s*\d+,\s*(\d+),\s*\d+,\s*([^,\]\s]+)`)
	amDeathPattern       = regexp.MustCompile(`\[\s*\d+,\s*(\d+),\s*([^,\]\s]+)`)
	pidReferencePattern  = regexp.MustCompile(`(?i)\b(?:pid|process|tid)\s*[:=]?\s*(\d+)\b`)
	pidPattern           = regexp.MustCompile(`^[1-9][0-9]*$`)
)

type crashContext struct{ remaining, expires int }

// LogcatFilter accepts the selected package and its known processes. Native
// backtraces are admitted only after an explicit target-process marker and only
// from that crash emitter, for at most 192 lines / 512 input lines. An unrelated
// crash marker immediately closes that emitter's context. Use -v threadtime.
// SetPIDs replaces the complete live PID set. SetMainPIDs refreshes only main
// processes, retaining target subprocesses learned from system lifecycle events.
type LogcatFilter struct {
	mu       sync.Mutex
	pkg      string
	pids     map[string]bool
	mainPIDs map[string]bool
	crashes  map[string]crashContext
	sequence int
}

func NewLogcatFilter(pkg string, pids ...string) *LogcatFilter {
	f := &LogcatFilter{pkg: strings.TrimSpace(pkg), crashes: make(map[string]crashContext)}
	f.SetPIDs(pids...)
	return f
}

// SetPIDs replaces all known PIDs, including subprocesses learned from logcat.
// Supplied PIDs also become the initial main-PID snapshot for SetMainPIDs.
func (f *LogcatFilter) SetPIDs(pids ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pids = make(map[string]bool, len(pids))
	f.mainPIDs = make(map[string]bool, len(pids))
	for _, pid := range pids {
		if pidPattern.MatchString(pid) {
			f.pids[pid] = true
			f.mainPIDs[pid] = true
		}
	}
}

// SetMainPIDs updates the main-package PID snapshot, retiring its prior PIDs
// while preserving package:subprocess PIDs learned from system events. An empty
// snapshot retires all known main PIDs. Death, kill and PID-reuse events still
// retire both main and subprocess PIDs immediately.
func (f *LogcatFilter) SetMainPIDs(pids ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for pid := range f.mainPIDs {
		delete(f.pids, pid)
	}
	f.mainPIDs = make(map[string]bool, len(pids))
	for _, pid := range pids {
		if pidPattern.MatchString(pid) {
			f.pids[pid] = true
			f.mainPIDs[pid] = true
		}
	}
}

// The caller holds f.mu. A system start may reuse a former main PID for a
// subprocess; dropping its old classification prevents the next main poll
// from removing that newly learned subprocess.
func (f *LogcatFilter) rememberPID(pid, process string) {
	f.pids[pid] = true
	if process == f.pkg {
		f.mainPIDs[pid] = true
	} else {
		delete(f.mainPIDs, pid)
	}
}

func (f *LogcatFilter) retirePID(pid string) {
	delete(f.pids, pid)
	delete(f.mainPIDs, pid)
}

// FilterLogcat is the stateless convenience form. Use LogcatFilter to retain
// discovered PIDs and native-crash continuation lines across calls.
func FilterLogcat(line, pkg string, pids []string) bool {
	return NewLogcatFilter(pkg, pids...).Allow(line)
}

type logLine struct{ pid, tid, tag, message string }

func parseLogLine(line string) logLine {
	for _, pattern := range []*regexp.Regexp{threadtimePattern, epochPattern} {
		if m := pattern.FindStringSubmatch(line); m != nil {
			return logLine{pid: m[1], tid: m[2], tag: strings.TrimSpace(m[3]), message: m[4]}
		}
	}
	if m := briefPattern.FindStringSubmatch(line); m != nil {
		return logLine{pid: m[2], tid: m[2], tag: strings.TrimSpace(m[1]), message: m[3]}
	}
	return logLine{message: line}
}

func packageNameChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.'
}

func mentionsPackage(message, pkg string) bool {
	if pkg == "" {
		return false
	}
	for offset := 0; offset < len(message); {
		i := strings.Index(message[offset:], pkg)
		if i < 0 {
			return false
		}
		i += offset
		end := i + len(pkg)
		if (i == 0 || !packageNameChar(message[i-1])) && (end == len(message) || !packageNameChar(message[end])) {
			return true
		}
		offset = end
	}
	return false
}

func (f *LogcatFilter) targetProcess(process string) bool {
	return process == f.pkg || strings.HasPrefix(process, f.pkg+":")
}

func systemTag(tag string) bool {
	switch tag {
	case "ActivityManager", "ActivityTaskManager", "AndroidRuntime", "DEBUG", "libc", "tombstoned", "crash_dump32", "crash_dump64", "Zygote", "zygote", "zygote64", "am_proc_start", "am_proc_died", "am_kill", "am_crash", "am_anr":
		return true
	}
	return false
}

func crashTag(tag string) bool {
	switch tag {
	case "DEBUG", "AndroidRuntime", "crash_dump32", "crash_dump64":
		return true
	}
	return false
}

func (f *LogcatFilter) Allow(line string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pkg == "" {
		return false
	}
	f.sequence++
	parsed := parseLogLine(line)
	emitter := parsed.pid + ":" + parsed.tid + ":" + parsed.tag
	for key, context := range f.crashes {
		if context.expires < f.sequence {
			delete(f.crashes, key)
		}
	}
	matched := mentionsPackage(parsed.message, f.pkg)
	if systemTag(parsed.tag) {
		if m := startProcessPattern.FindStringSubmatch(parsed.message); m != nil {
			if f.targetProcess(m[2]) {
				f.rememberPID(m[1], m[2])
				matched = true
			} else {
				f.retirePID(m[1])
			}
		}
		if parsed.tag == "am_proc_start" {
			if m := amStartPattern.FindStringSubmatch(parsed.message); m != nil {
				if f.targetProcess(m[2]) {
					f.rememberPID(m[1], m[2])
					matched = true
				} else {
					f.retirePID(m[1])
				}
			}
		}
		if m := processPattern.FindStringSubmatch(parsed.message); m != nil {
			if f.targetProcess(m[1]) {
				f.rememberPID(m[2], m[1])
				matched = true
			} else {
				f.retirePID(m[2])
				delete(f.crashes, emitter)
			}
		}
		if m := nativeProcessPattern.FindStringSubmatch(parsed.message); m != nil {
			if f.targetProcess(m[2]) {
				matched = true
				if parsed.pid != "" && crashTag(parsed.tag) {
					f.crashes[emitter] = crashContext{remaining: 192, expires: f.sequence + 512}
				}
			} else {
				delete(f.crashes, emitter)
				f.retirePID(m[1])
				return false
			}
		}
		// A new native crash header ends a preceding process's backtrace.
		if strings.Contains(parsed.message, "*** *** ***") {
			delete(f.crashes, emitter)
		}
		if m := deadProcessPattern.FindStringSubmatch(parsed.message); m != nil {
			if f.targetProcess(m[1]) {
				matched = true
			}
			f.retirePID(m[2])
		}
		if m := killProcessPattern.FindStringSubmatch(parsed.message); m != nil {
			if f.targetProcess(m[2]) {
				matched = true
			}
			f.retirePID(m[1])
		}
		if parsed.tag == "am_proc_died" || parsed.tag == "am_kill" {
			if m := amDeathPattern.FindStringSubmatch(parsed.message); m != nil {
				f.retirePID(m[1])
			}
		}
		for _, m := range pidReferencePattern.FindAllStringSubmatch(parsed.message, -1) {
			if f.pids[m[1]] {
				matched = true
				break
			}
		}
	}
	if matched || f.pids[parsed.pid] {
		return true
	}
	if crashTag(parsed.tag) && parsed.pid != "" {
		if context, ok := f.crashes[emitter]; ok && context.remaining > 0 {
			context.remaining--
			f.crashes[emitter] = context
			return true
		}
	}
	return false
}
