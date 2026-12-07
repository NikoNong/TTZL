package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCloseWaitsForBufferedLogBeforeSealing(t *testing.T) {
	a, e := newApp(context.Background(), filepath.Join(t.TempDir(), "data"), filepath.Join(t.TempDir(), "games"), "test", "127.0.0.1:1234")
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	a.runCancel = cancel
	a.runDone = done
	a.runActive = true
	s := a.session
	result := make(chan error, 1)
	go func() {
		<-ctx.Done()
		time.Sleep(25 * time.Millisecond)
		result <- s.AppendLog("last crash line already queued in the collector")
		s.Finish("collector-drained", nil)
		close(done)
	}()
	a.close()
	if e := <-result; e != nil {
		t.Fatal("close sealed before collector drained:", e)
	}
	b, e := os.ReadFile(filepath.Join(s.Dir, "logcat.log"))
	if e != nil || !strings.Contains(string(b), "last crash line") {
		t.Fatalf("lost tail: %s %v", b, e)
	}
}

func TestPackageChildrenAreNotEngineProof(t *testing.T) {
	got := packageChildPIDs("PID NAME\n110 com.example.game\n111 com.example.game:puf_savebridge\n112 com.example.game:puf_diagnostics\n113 com.example.game2:puf_savebridge\nnope com.example.game:bad", "com.example.game")
	if strings.Join(got, ",") != "111,112" {
		t.Fatalf("unexpected helper PID selection: %v", got)
	}
}
