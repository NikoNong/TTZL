package main

import (
	"archive/zip"
	"bytes"
	"crypto/md5"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"ttzlpc/internal/apkmeta"
)

// A tiny independent fixture in the documented mobile interchange format.
func saveAPIFixture(crownless bool, stars byte) map[string][]byte {
	id := []byte("desktop")
	body := []byte{10, 0, 18, 7, 18, 5, 8, 0x91, 0x4e, 16, stars, 26, byte(len(id))}
	body = append(body, id...)
	hq := make([]byte, 28)
	magic, domain := uint32(0x45415359), "ew6android"
	if crownless {
		magic, domain = 0x31535743, "crownless1"
	}
	binary.LittleEndian.PutUint32(hq, magic)
	binary.LittleEndian.PutUint32(hq[4:], 117)
	binary.LittleEndian.PutUint32(hq[8:], uint32(len(body)))
	digest := md5.Sum(append(append([]byte{}, body...), []byte(domain)...))
	copy(hq[12:], digest[:])
	hq = append(hq, body...)
	uuid := make([]byte, 28)
	binary.LittleEndian.PutUint32(uuid, 1)
	binary.LittleEndian.PutUint32(uuid[4:], uint32(len(id)))
	digest = md5.Sum(append(append([]byte{}, id...), []byte("androiduuid")...))
	copy(uuid[12:], digest[:])
	uuid = append(uuid, id...)
	return map[string][]byte{"headquarter.sav": hq, "headquarter.bak": hq, "uuid.sav": uuid}
}
func saveAPIZIP(t *testing.T, path string, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, data := range files {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSaveHTTPPreviewApplyExportRestore(t *testing.T) {
	for _, tc := range []struct {
		target, mode    string
		sourceCrownless bool
	}{{"ttzl", "original", false}, {"crownless", "from-original", false}, {"crownless", "crownless", true}} {
		t.Run(tc.mode, func(t *testing.T) { exerciseSaveHTTP(t, tc.target, tc.mode, tc.sourceCrownless) })
	}
}

func exerciseSaveHTTP(t *testing.T, target, mode string, sourceCrownless bool) {
	a := integrationApp(t)
	for i := range a.settings.Profiles {
		if a.settings.Profiles[i].ID == target {
			a.settings.Profiles[i].Game = &apkmeta.Info{Package: "com.easytech." + target}
		}
	}
	dir, err := a.saveProfileDir(target)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	before := saveAPIFixture(target == "crownless", 1)
	for name, data := range before {
		if err = os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	source := filepath.Join(t.TempDir(), "mobile.zip")
	sourceBytes := saveAPIZIP(t, source, saveAPIFixture(sourceCrownless, 3))
	request := func(path string, body any) (int, []byte, string) {
		b, _ := json.Marshal(body)
		w := appRequest(a, "POST", path, string(b), a.token, a.host, "", "application/json")
		return w.Code, w.Body.Bytes(), w.Header().Get("Content-Type")
	}
	code, data, _ := request("/api/saves/preview", map[string]string{"mode": mode, "sourcePath": source})
	if code != 200 {
		t.Fatalf("preview %d %s", code, data)
	}
	var preview struct {
		PreviewID string `json:"previewId"`
	}
	if err = json.Unmarshal(data, &preview); err != nil || preview.PreviewID == "" {
		t.Fatalf("preview %s", data)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "headquarter.sav"))
	if !bytes.Equal(got, before["headquarter.sav"]) {
		t.Fatal("preview wrote the save")
	}
	a.runActive = true
	code, _, _ = request("/api/saves/import", map[string]string{"previewId": preview.PreviewID})
	if code != 409 {
		t.Fatal("running game import accepted")
	}
	a.runActive = false
	code, data, _ = request("/api/saves/import", map[string]string{"previewId": preview.PreviewID})
	if code != 200 {
		t.Fatalf("apply %d %s", code, data)
	}
	got, _ = os.ReadFile(filepath.Join(dir, "headquarter.sav"))
	if bytes.Equal(got, before["headquarter.sav"]) {
		t.Fatal("apply did not update the save")
	}
	code, _, _ = request("/api/saves/import", map[string]string{"previewId": preview.PreviewID})
	if code != 409 {
		t.Fatal("consumed preview accepted")
	}
	code, data, kind := request("/api/saves/export", map[string]string{"target": target})
	if code != 200 || kind != "application/zip" {
		t.Fatalf("export %d %s", code, data)
	}
	if _, err = zip.NewReader(bytes.NewReader(data), int64(len(data))); err != nil {
		t.Fatal(err)
	}
	code, data, _ = request("/api/saves/restore", map[string]string{"target": target})
	if code != 200 {
		t.Fatalf("restore %d %s", code, data)
	}
	for name, expected := range before {
		got, err = os.ReadFile(filepath.Join(dir, name))
		if err != nil || !bytes.Equal(expected, got) {
			t.Fatalf("restore changed %s", name)
		}
	}
	got, _ = os.ReadFile(source)
	if !bytes.Equal(got, sourceBytes) {
		t.Fatal("mobile input was changed")
	}
	if a.busy {
		t.Fatal("save operation left game-start locked")
	}
}

func TestSaveHTTPOriginalProducesDownloadWithoutInstalledGame(t *testing.T) {
	a := integrationApp(t)
	root := t.TempDir()
	source, base := filepath.Join(root, "crownless.zip"), filepath.Join(root, "original.zip")
	saveAPIZIP(t, source, saveAPIFixture(true, 3))
	before := saveAPIZIP(t, base, saveAPIFixture(false, 1))
	body, _ := json.Marshal(map[string]string{"mode": "to-original", "sourcePath": source, "originalPath": base, "originalCatalog": "purgatory-11.18.1"})
	w := appRequest(a, "POST", "/api/saves/preview", string(body), a.token, a.host, "", "application/json")
	if w.Code != 200 {
		t.Fatalf("preview %d %s", w.Code, w.Body.String())
	}
	var p struct {
		PreviewID string `json:"previewId"`
	}
	json.Unmarshal(w.Body.Bytes(), &p)
	body, _ = json.Marshal(map[string]string{"previewId": p.PreviewID})
	w = appRequest(a, "POST", "/api/saves/import", string(body), a.token, a.host, "", "application/json")
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("convert %d %s", w.Code, w.Body.String())
	}
	if bytes.Equal(before, w.Body.Bytes()) {
		t.Fatal("progress did not merge")
	}
	got, _ := os.ReadFile(base)
	if !bytes.Equal(before, got) {
		t.Fatal("original input was changed")
	}
	if _, err := os.Stat(filepath.Join(a.home, "games")); !os.IsNotExist(err) {
		t.Fatal("conversion wrote to game profiles")
	}
}
