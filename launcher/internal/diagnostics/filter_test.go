package diagnostics

import (
	"fmt"
	"strings"
	"sync"
	"testing"
)

func logLineFor(pid, tag, msg string) string {
	return fmt.Sprintf("12-03 18:20:00.123 %s %s E %s: %s", pid, pid, tag, msg)
}

func TestFilterPackageAndExactPID(t *testing.T) {
	cases := []struct {
		line string
		want bool
	}{
		{logLineFor("123", "Game", "render error"), true},
		{logLineFor("1234", "Other", "private content"), false},
		{logLineFor("20", "ActivityManager", "Starting com.test.game/.MainActivity"), true},
		{logLineFor("20", "ActivityManager", "Starting com.test.game2/.MainActivity"), false},
		{logLineFor("20", "ActivityManager", "Starting com.test.game.remote/.MainActivity"), false},
		{logLineFor("20", "ActivityManager", "Starting com.test.game:service"), true},
		{logLineFor("20", "tombstoned", "received crash request for pid 123"), true},
		{logLineFor("20", "Other", "received crash request for pid 123"), false},
		{logLineFor("20", "DEBUG", "*** *** *** ***"), false},
		{"E/Game( 123): crash", true},
		{"1700000000.123 123 123 E Game: crash", true},
	}
	for _, tc := range cases {
		if got := FilterLogcat(tc.line, "com.test.game", []string{"123"}); got != tc.want {
			t.Errorf("Allow(%q)=%v want %v", tc.line, got, tc.want)
		}
	}
	if FilterLogcat(logLineFor("123", "Other", "private"), "", []string{"123"}) {
		t.Fatal("empty package must reject")
	}
}

func TestFilterLearnsAndRetiresPIDs(t *testing.T) {
	f := NewLogcatFilter("com.test.game")
	if !f.Allow(logLineFor("20", "ActivityManager", "Start proc 321:com.test.game/u0a123 for activity")) {
		t.Fatal("lost process start")
	}
	if !f.Allow(logLineFor("321", "Game", "renderer failed")) {
		t.Fatal("did not learn target PID")
	}
	if !f.Allow(logLineFor("20", "ActivityManager", "Process com.test.game (pid 321) has died")) {
		t.Fatal("lost process death")
	}
	if f.Allow(logLineFor("321", "Other", "new process private data")) {
		t.Fatal("dead PID retained")
	}
	f.SetPIDs("456")
	f.Allow(logLineFor("20", "ActivityManager", "Start proc 456:com.other.app/u0a100 for activity"))
	if f.Allow(logLineFor("456", "Other", "recycled PID")) {
		t.Fatal("recycled PID retained")
	}
	if !f.Allow(logLineFor("20", "am_proc_start", "[0,789,10123,com.test.game,activity,main]")) {
		t.Fatal("lost am_proc_start")
	}
	if !f.Allow(logLineFor("789", "Game", "boot")) {
		t.Fatal("event buffer PID not learned")
	}
	if !f.Allow(logLineFor("20", "am_proc_died", "[0,789,com.test.game,0,0]")) {
		t.Fatal("lost event process death")
	}
	if f.Allow(logLineFor("789", "Other", "recycled PID")) {
		t.Fatal("event death did not retire PID")
	}
}

func TestMainPIDRefreshPreservesLearnedSubprocesses(t *testing.T) {
	f := NewLogcatFilter("com.test.game", "100")
	if !f.Allow(logLineFor("20", "ActivityManager", "Start proc 201:com.test.game:puf_savebridge/u0a123 for service")) {
		t.Fatal("save bridge start was not recognized")
	}
	if !f.Allow(logLineFor("20", "am_proc_start", "[0,202,10123,com.test.game:puf_diagnostics,service,diagnostics]")) {
		t.Fatal("diagnostics subprocess start was not recognized")
	}
	for _, mainPID := range []string{"100", "100", "101"} {
		f.SetMainPIDs(mainPID)
		for _, childPID := range []string{"201", "202"} {
			if !f.Allow(logLineFor(childPID, "Worker", "ordinary subprocess output")) {
				t.Fatalf("main PID refresh dropped subprocess %s", childPID)
			}
		}
		if !f.Allow(logLineFor(mainPID, "Game", "ordinary main process output")) {
			t.Fatalf("main PID %s was not updated", mainPID)
		}
	}
	if f.Allow(logLineFor("100", "Other", "recycled former main PID")) {
		t.Fatal("previous main PID was retained after refresh")
	}
	f.SetMainPIDs()
	if f.Allow(logLineFor("101", "Other", "main process no longer exists")) {
		t.Fatal("empty main PID snapshot did not retire prior main PID")
	}
	if !f.Allow(logLineFor("201", "Worker", "subprocess remains alive")) {
		t.Fatal("empty main PID snapshot dropped a subprocess")
	}
	if !f.Allow(logLineFor("20", "ActivityManager", "Process com.test.game:puf_savebridge (pid 201) has died")) {
		t.Fatal("subprocess death was not included")
	}
	if !f.Allow(logLineFor("20", "am_proc_died", "[0,202,com.test.game:puf_diagnostics,0,0]")) {
		t.Fatal("event-buffer subprocess death was not included")
	}
	f.SetMainPIDs("102")
	for _, childPID := range []string{"201", "202"} {
		if f.Allow(logLineFor(childPID, "Other", "private output after PID reuse")) {
			t.Fatalf("dead subprocess PID %s was retained or resurrected", childPID)
		}
	}
}

func TestSubprocessPIDReuseAndFullSnapshotReplacement(t *testing.T) {
	f := NewLogcatFilter("com.test.game", "100")
	// A new target subprocess may reuse the PID of a previous main process.
	f.Allow(logLineFor("20", "ActivityManager", "Start proc 100:com.test.game:puf_savebridge/u0a123 for service"))
	f.SetMainPIDs("101")
	if !f.Allow(logLineFor("100", "Worker", "new subprocess output")) {
		t.Fatal("old main classification removed the new subprocess")
	}
	// An unrelated process reusing that child PID must retire it immediately.
	f.Allow(logLineFor("20", "ActivityManager", "Start proc 100:com.other.app/u0a100 for service"))
	f.SetMainPIDs("101")
	if f.Allow(logLineFor("100", "Other", "unrelated application output")) {
		t.Fatal("main refresh resurrected an unrelated recycled PID")
	}
	f.Allow(logLineFor("20", "ActivityManager", "Start proc 201:com.test.game:puf_diagnostics/u0a123 for service"))
	f.SetPIDs("101")
	if f.Allow(logLineFor("201", "Worker", "not present in full snapshot")) {
		t.Fatal("SetPIDs no longer replaces the complete PID set")
	}
}

func TestMainPIDPollingAndSubprocessLogFilteringAreConcurrent(t *testing.T) {
	f := NewLogcatFilter("com.test.game", "100")
	f.Allow(logLineFor("20", "ActivityManager", "Start proc 201:com.test.game:puf_savebridge/u0a123 for service"))
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			f.SetMainPIDs(fmt.Sprint(100 + i%2))
		}
	}()
	for i := 0; i < 200; i++ {
		if !f.Allow(logLineFor("201", "Worker", "subprocess message")) {
			t.Error("concurrent poll dropped subprocess PID")
			break
		}
		if f.Allow(logLineFor("301", "Other", "unrelated application message")) {
			t.Error("concurrent poll admitted unrelated PID")
			break
		}
	}
	wg.Wait()
}

func TestNativeCrashContextIsBoundedAndIsolated(t *testing.T) {
	f := NewLogcatFilter("com.test.game")
	if f.Allow(logLineFor("900", "DEBUG", "backtrace: unrelated")) {
		t.Fatal("unanchored native context included")
	}
	if !f.Allow(logLineFor("900", "DEBUG", "pid: 321, tid: 322, name: render >>> com.test.game <<<")) {
		t.Fatal("lost target crash marker")
	}
	if f.Allow(logLineFor("901", "DEBUG", "backtrace: private other process")) {
		t.Fatal("different crash emitter included")
	}
	if f.Allow(logLineFor("900", "Other", "private unrelated tag")) {
		t.Fatal("different tag included")
	}
	if !f.Allow(logLineFor("900", "DEBUG", "#00 pc 00001234 /data/app/libgame.so")) {
		t.Fatal("lost target native frame")
	}
	if f.Allow(logLineFor("900", "DEBUG", "pid: 777, tid: 777, name: other >>> com.other.app <<<")) {
		t.Fatal("other crash marker included")
	}
	if f.Allow(logLineFor("900", "DEBUG", "#00 pc private other frame")) {
		t.Fatal("other crash continuation included")
	}
	f.Allow(logLineFor("900", "DEBUG", "pid: 321, tid: 322, name: render >>> com.test.game <<<"))
	for i := 0; i < 192; i++ {
		if !f.Allow(logLineFor("900", "DEBUG", "#00 pc frame")) {
			t.Fatalf("context ended at %d", i)
		}
	}
	if f.Allow(logLineFor("900", "DEBUG", "frame beyond limit")) {
		t.Fatal("unbounded native context")
	}
	f.Allow(logLineFor("900", "DEBUG", "pid: 321, tid: 322, name: render >>> com.test.game <<<"))
	for i := 0; i < 513; i++ {
		f.Allow(logLineFor("777", "Other", "noise"))
	}
	if f.Allow(logLineFor("900", "DEBUG", "stale frame")) {
		t.Fatal("expired crash context included")
	}
}

func TestRedactionPreservesDebugSignals(t *testing.T) {
	in := `Fatal signal 11 package=com.test.game email=alice@example.com token=xyz password="has spaces" Authorization: Bearer abc.def /home/alice/games C:\Users\Alice\Games\x.apk /data/user/0/com.test.game {"access_token":"JSON_SECRET"}`
	out := Redact(in)
	for _, secret := range []string{"alice@example.com", "xyz", "has spaces", "abc.def", "/home/alice", `\Users\Alice`, "JSON_SECRET"} {
		if strings.Contains(out, secret) {
			t.Errorf("secret %q remained: %s", secret, out)
		}
	}
	for _, signal := range []string{"Fatal signal 11", "com.test.game", "/data/user/0/com.test.game", "Games"} {
		if !strings.Contains(out, signal) {
			t.Errorf("debug signal lost: %q", signal)
		}
	}
}
