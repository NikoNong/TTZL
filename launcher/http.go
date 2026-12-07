package main

import (
	"bytes"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"
)

//go:embed web/*
var webFiles embed.FS

func (a *app) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'nonce-"+a.token+"'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'")
	if r.Host != a.host {
		http.Error(w, "只允许本机访问", http.StatusForbidden)
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" && origin != "http://"+a.host {
		http.Error(w, "来源不匹配", http.StatusForbidden)
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		if r.Method != "GET" && r.Method != "HEAD" {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		name := r.URL.Path
		if name == "/" {
			name = "/index.html"
		}
		if name != "/index.html" && name != "/app.js" && name != "/style.css" && name != "/ttzl-icon.png" && name != "/crownless-icon.png" {
			http.NotFound(w, r)
			return
		}
		data, e := webFiles.ReadFile("web" + name)
		if e != nil {
			http.NotFound(w, r)
			return
		}
		if name == "/index.html" {
			tokenJSON, _ := json.Marshal(a.token)
			injection := "<script nonce=\"" + a.token + "\">window.TTZL_TOKEN=" + string(tokenJSON) + ";</script>"
			data = []byte(strings.Replace(string(data), "<!-- TTZL_TOKEN -->", injection, 1))
		}
		w.Header().Set("Content-Type", mime.TypeByExtension(filepath.Ext(name)))
		if r.Method == "GET" {
			w.Write(data)
		}
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-TTZL-Token")), []byte(a.token)) != 1 {
		apiError(w, http.StatusForbidden, errors.New("本机启动器会话已失效，请重新打开窗口"))
		return
	}
	if r.Method == "GET" {
		switch r.URL.Path {
		case "/api/status":
			apiJSON(w, a.status())
			return
		case "/api/saves/status":
			apiJSON(w, a.saveStatus())
			return
		case "/api/games":
			files, e := a.gameFiles()
			if e != nil {
				apiError(w, 400, e)
			} else {
				apiJSON(w, map[string]any{"files": files})
			}
			return
		default:
			apiError(w, 404, errors.New("没有这个接口"))
			return
		}
	}
	if r.Method != "POST" {
		apiError(w, 405, errors.New("请求方法不支持"))
		return
	}
	contentType, _, typeErr := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if typeErr != nil || contentType != "application/json" {
		apiError(w, 415, errors.New("需要 JSON 请求"))
		return
	}
	var req apiRequest
	body, bodyErr := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if bodyErr != nil {
		apiError(w, 400, bodyErr)
		return
	}
	body = bytes.TrimSpace(body)
	if len(body) < 2 || body[0] != '{' || body[len(body)-1] != '}' {
		apiError(w, 400, errors.New("需要一个 JSON 对象"))
		return
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if e := decoder.Decode(&req); e != nil {
		apiError(w, 400, e)
		return
	}
	if e := decoder.Decode(new(any)); e != io.EOF {
		apiError(w, 400, errors.New("只接受一个 JSON 对象"))
		return
	}
	var e error
	if strings.HasPrefix(r.URL.Path, "/api/saves/") {
		a.serveSaves(w, r, req)
		return
	}
	switch r.URL.Path {
	case "/api/import":
		if strings.TrimSpace(req.Path) == "" {
			e = errors.New("请选择 APK 或 APKS 文件")
		} else {
			e = a.operation("正在检查游戏包…", func() error { return a.importAPK(req.Path) })
		}
	case "/api/browse":
		var p string
		if req.Kind == "zip" {
			p, e = browseZIP()
		} else if req.Kind == "" || req.Kind == "apk" {
			p, e = browseAPK()
		} else {
			e = errors.New("文件类型不支持")
		}
		if e == nil {
			apiJSON(w, map[string]string{"path": p})
			return
		}
	case "/api/profile":
		e = a.setProfile(req.ID)
	case "/api/start":
		e = a.operation("正在准备游戏…", a.startBundledGame)
	case "/api/export":
		name := "TTZL-Diagnostics-" + time.Now().Format("20060102-150405") + ".zip"
		// The archive is built before sending headers so a disk error cannot masquerade as a ZIP.
		path, warning, exportErr := a.prepareExport()
		if exportErr != nil {
			apiError(w, 500, exportErr)
			return
		}
		if warning != "" {
			w.Header().Set("X-TTZL-Export-Warning", url.QueryEscape(warning))
		}
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
		w.Header().Set("Content-Type", "application/zip")
		http.ServeFile(w, r, path)
		return
	case "/api/quit":
		a.mu.Lock()
		e = a.idleLocked()
		if e == nil {
			a.closing = true
		}
		a.mu.Unlock()
		if e != nil {
			apiError(w, http.StatusConflict, e)
			return
		}
		apiJSON(w, map[string]bool{"ok": true})
		go func() {
			time.Sleep(100 * time.Millisecond)
			if a.quit != nil {
				a.quit()
			}
		}()
		return
	default:
		apiError(w, 404, errors.New("没有这个接口"))
		return
	}
	if e != nil {
		apiError(w, http.StatusConflict, e)
		return
	}
	apiJSON(w, map[string]bool{"ok": true})
}
func apiJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(value)
}
func apiError(w http.ResponseWriter, status int, e error) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": e.Error()})
}
