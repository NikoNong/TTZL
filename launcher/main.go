package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"
)

const appVersion = "0.2.2"

func main() {
	homeFlag := flag.String("home", "", "launcher data directory")
	gameFlag := flag.String("game-dir", "", "directory containing tt zl / Crownless APK subfolders")
	runtimeFlag := flag.String("runtime-dir", "", "bundled runtime directory")
	addr := flag.String("addr", "127.0.0.1:0", "loopback listener")
	noBrowser := flag.Bool("no-browser", false, "do not open the application window")
	version := flag.Bool("version", false, "show version")
	flag.Parse()
	if *version {
		fmt.Println("TTZL Desktop", appVersion)
		return
	}
	exe, err := os.Executable()
	if err != nil {
		fatal(err)
	}
	home := *homeFlag
	if home == "" {
		base, e := os.UserConfigDir()
		if e != nil {
			fatal(e)
		}
		home = filepath.Join(base, "TTZLDesktop")
	}
	home, err = filepath.Abs(home)
	if err != nil {
		fatal(err)
	}
	gameDir := *gameFlag
	if gameDir == "" {
		gameDir = filepath.Join(filepath.Dir(exe), "游戏包")
	}
	gameDir, err = filepath.Abs(gameDir)
	if err != nil {
		fatal(err)
	}
	if err = os.MkdirAll(home, 0700); err != nil {
		fatal(err)
	}
	connectionPath := filepath.Join(home, "connection.json")
	if previous, ok := existingConnection(connectionPath); ok {
		if !*noBrowser {
			openWindow(previous.URL)
		}
		fmt.Println(previous.URL)
		return
	}
	host, _, err := net.SplitHostPort(*addr)
	if err != nil || (host != "127.0.0.1" && host != "localhost" && host != "::1") {
		fatal(fmt.Errorf("只允许本机回环地址"))
	}
	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		fatal(err)
	}
	b := make([]byte, 32)
	if _, err = rand.Read(b); err != nil {
		fatal(err)
	}
	token := hex.EncodeToString(b)
	url := "http://" + listener.Addr().String()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app, err := newApp(ctx, home, gameDir, token, listener.Addr().String())
	if err != nil {
		fatal(err)
	}
	if *runtimeFlag != "" {
		app.configureBundle(*runtimeFlag)
	}
	defer app.close()
	srv := &http.Server{Handler: app, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10}
	app.quit = func() {
		cancel()
		go func() {
			c, stop := context.WithTimeout(context.Background(), 5*time.Second)
			defer stop()
			srv.Shutdown(c)
		}()
	}
	c := connection{URL: url, Token: token, PID: os.Getpid()}
	if err = writeJSON(connectionPath, c); err != nil {
		fatal(err)
	}
	defer os.Remove(connectionPath)
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt)
	defer signal.Stop(signals)
	go func() {
		select {
		case <-signals:
			app.quit()
		case <-ctx.Done():
		}
	}()
	fmt.Println("TTZL_LOCAL_URL=" + url)
	if !*noBrowser {
		if err = openWindow(url); err != nil {
			app.event("打开窗口失败，请在浏览器打开 " + url)
		}
	}
	go app.autoImport()
	if err = srv.Serve(listener); err != nil && err != http.ErrServerClosed {
		fatal(err)
	}
}

type connection struct {
	URL, Token string
	PID        int
}

func existingConnection(path string) (connection, bool) {
	var c connection
	b, e := os.ReadFile(path)
	if e != nil || json.Unmarshal(b, &c) != nil {
		return c, false
	}
	if !strings.HasPrefix(c.URL, "http://127.0.0.1:") && !strings.HasPrefix(c.URL, "http://[::1]:") {
		return c, false
	}
	request, e := http.NewRequest("GET", c.URL+"/api/status", nil)
	if e != nil {
		return c, false
	}
	request.Header.Set("X-TTZL-Token", c.Token)
	client := http.Client{Timeout: time.Second}
	response, e := client.Do(request)
	if e != nil {
		return c, false
	}
	defer response.Body.Close()
	return c, response.StatusCode == 200
}
func fatal(err error) { fmt.Fprintln(os.Stderr, err); showError(err.Error()); os.Exit(1) }
