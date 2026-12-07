package savemanager

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
)

type archive struct {
	files map[string][]byte
	full  bool
}

func nestedState(name string) bool {
	return name == "files/ew6_buff_state_v1.dat" || name == "files/ew6_buff_state_v1.dat.tmp"
}
func safeName(name string) bool {
	if nestedState(name) {
		return true
	}
	if len(name) < 1 || len(name) > 64 || name[0] == '.' || strings.HasSuffix(name, ".") || name == "cw-difficulty2918.tmp" {
		return false
	}
	// Windows ignores suffixes on DOS device names and trailing dots. Reject
	// these everywhere so an archive has the same meaning on every desktop.
	base := strings.ToUpper(strings.SplitN(name, ".", 2)[0])
	if base == "CON" || base == "PRN" || base == "AUX" || base == "NUL" || len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && base[3] >= '1' && base[3] <= '9' {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-') {
			return false
		}
	}
	return true
}
func allowedName(name string) bool {
	if !safeName(name) || name == "crownless_test_reset149.cfg" {
		return false
	}
	return nestedState(name) || strings.HasSuffix(name, ".sav") || strings.HasSuffix(name, ".bak") || strings.HasSuffix(name, ".cfg") || strings.HasSuffix(name, ".dat") || manualSlotMeta(name) || name == "ew6claims_v1.bin" || name == "crownless_skillpos99.bin" || name == "ch_battle.bin" || name == "ew6_active_cd_v2.bin"
}

// Audited in original 2.9.6: group*100+slot, groups 0..2 and slots 1..6.
// The native slot UI treats the save as absent when this 32-byte companion is
// missing. No other .meta or .meta.tmp files are included by this exception.
func manualSlotMeta(name string) bool {
	switch name {
	case "mcs1.meta", "mcs2.meta", "mcs3.meta", "mcs4.meta", "mcs5.meta", "mcs6.meta",
		"mcs101.meta", "mcs102.meta", "mcs103.meta", "mcs104.meta", "mcs105.meta", "mcs106.meta",
		"mcs201.meta", "mcs202.meta", "mcs203.meta", "mcs204.meta", "mcs205.meta", "mcs206.meta":
		return true
	}
	return false
}
func deviceBound(name string) bool {
	return name == uuidFile || name == "update.json" || name == "newindex.json"
}
func sortedNames(files map[string][]byte) []string {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}
func cloneFiles(files map[string][]byte) map[string][]byte {
	out := make(map[string][]byte, len(files))
	for n, b := range files {
		out[n] = append([]byte(nil), b...)
	}
	return out
}

func readArchive(data []byte, allowHQ bool) (archive, error) {
	if len(data) > MaxArchiveSize {
		return archive{}, errors.New("文件过大，不是受支持的存档包")
	}
	if allowHQ && isHQ(data) {
		if err := checkHQ(data); err != nil {
			return archive{}, err
		}
		return archive{files: map[string][]byte{headquarters: append([]byte(nil), data...)}}, nil
	}
	files, err := readZIP(data)
	if err != nil {
		return archive{}, err
	}
	if err = checkHQ(files[headquarters]); err != nil {
		return archive{}, err
	}
	return archive{files: files, full: true}, nil
}

func readZIP(data []byte) (map[string][]byte, error) {
	if len(data) < 22 || len(data) > MaxArchiveSize || (binary.LittleEndian.Uint32(data) != 0x04034b50 && binary.LittleEndian.Uint32(data) != 0x06054b50) {
		return nil, errors.New("认不出这个文件，请选择游戏导出的完整存档 ZIP")
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("存档 ZIP 已损坏：%w", err)
	}
	if len(zr.File) > MaxEntries {
		return nil, errors.New("存档 ZIP 文件数量超出限制")
	}
	if err = checkZIPHeaders(data, zr.File); err != nil {
		return nil, err
	}
	files := make(map[string][]byte, len(zr.File))
	caseNames := map[string]bool{}
	var total uint64
	for _, f := range zr.File {
		if !safeName(f.Name) || f.FileInfo().IsDir() || !f.Mode().IsRegular() || f.Flags&1 != 0 || f.Method != zip.Store && f.Method != zip.Deflate {
			return nil, fmt.Errorf("存档 ZIP 含不安全或不受支持的项目：%s", f.Name)
		}
		if caseNames[strings.ToLower(f.Name)] {
			return nil, errors.New("存档 ZIP 含重复文件")
		}
		caseNames[strings.ToLower(f.Name)] = true
		if f.UncompressedSize64 > MaxFileSize || total+f.UncompressedSize64 > MaxTotalSize {
			return nil, errors.New("存档 ZIP 解压大小超出限制")
		}
		total += f.UncompressedSize64
		r, err := f.Open()
		if err != nil {
			return nil, err
		}
		body, readErr := io.ReadAll(io.LimitReader(r, MaxFileSize+1))
		closeErr := r.Close()
		if readErr != nil {
			return nil, fmt.Errorf("存档 ZIP 校验失败：%w", readErr)
		}
		if closeErr != nil {
			return nil, closeErr
		}
		if uint64(len(body)) != f.UncompressedSize64 || len(body) > MaxFileSize {
			return nil, invalidFormat()
		}
		if f.Name == difficultyFile {
			if err = checkDifficulty(body); err != nil {
				return nil, err
			}
		}
		if manualSlotMeta(f.Name) {
			if err = checkManualMeta(body); err != nil {
				return nil, err
			}
		}
		files[f.Name] = body
	}
	return files, nil
}

// archive/zip validates CRCs, but does not compare the local filename with its
// central-directory filename. Compare both before accepting an archive.
func checkZIPHeaders(data []byte, files []*zip.File) error {
	eocd := -1
	for i := len(data) - 22; i >= 0 && i >= len(data)-65557; i-- {
		if binary.LittleEndian.Uint32(data[i:]) == 0x06054b50 && i+22+int(binary.LittleEndian.Uint16(data[i+20:])) == len(data) {
			eocd = i
			break
		}
	}
	if eocd < 0 {
		return invalidFormat()
	}
	e := data[eocd:]
	if binary.LittleEndian.Uint16(e[4:]) != 0 || binary.LittleEndian.Uint16(e[6:]) != 0 || int(binary.LittleEndian.Uint16(e[8:])) != len(files) || int(binary.LittleEndian.Uint16(e[10:])) != len(files) {
		return invalidFormat()
	}
	start, size := uint64(binary.LittleEndian.Uint32(e[16:])), uint64(binary.LittleEndian.Uint32(e[12:]))
	if start+size != uint64(eocd) {
		return invalidFormat()
	}
	at := int(start)
	for _, f := range files {
		if at+46 > eocd || binary.LittleEndian.Uint32(data[at:]) != 0x02014b50 {
			return invalidFormat()
		}
		c := data[at:]
		n, x, comment := int(binary.LittleEndian.Uint16(c[28:])), int(binary.LittleEndian.Uint16(c[30:])), int(binary.LittleEndian.Uint16(c[32:]))
		end := at + 46 + n + x + comment
		if end > eocd || binary.LittleEndian.Uint16(c[34:]) != 0 {
			return invalidFormat()
		}
		name := string(c[46 : 46+n])
		if name != f.Name {
			return invalidFormat()
		}
		off := uint64(binary.LittleEndian.Uint32(c[42:]))
		if off+30 > start {
			return invalidFormat()
		}
		l := data[int(off):]
		if binary.LittleEndian.Uint32(l) != 0x04034b50 {
			return invalidFormat()
		}
		ln, lx := uint64(binary.LittleEndian.Uint16(l[26:])), uint64(binary.LittleEndian.Uint16(l[28:]))
		body := off + 30 + ln + lx
		if body > start || body+f.CompressedSize64 > start || string(l[30:30+ln]) != name || binary.LittleEndian.Uint16(l[6:]) != f.Flags || binary.LittleEndian.Uint16(l[8:]) != f.Method {
			return invalidFormat()
		}
		if f.Flags&8 == 0 && (binary.LittleEndian.Uint32(l[14:]) != f.CRC32 || uint64(binary.LittleEndian.Uint32(l[18:])) != f.CompressedSize64 || uint64(binary.LittleEndian.Uint32(l[22:])) != f.UncompressedSize64) {
			return invalidFormat()
		}
		at = end
	}
	if at != eocd {
		return invalidFormat()
	}
	return nil
}

func validateFileSet(files map[string][]byte) error {
	if len(files) > MaxEntries {
		return errors.New("存档文件数量超出限制")
	}
	var total int
	caseNames := map[string]bool{}
	for name, b := range files {
		if !safeName(name) || len(b) > MaxFileSize || caseNames[strings.ToLower(name)] {
			return invalidFormat()
		}
		caseNames[strings.ToLower(name)] = true
		total += len(b)
		if total > MaxTotalSize {
			return errors.New("存档大小超出限制")
		}
		if name == difficultyFile {
			if err := checkDifficulty(b); err != nil {
				return err
			}
		}
		if manualSlotMeta(name) {
			if err := checkManualMeta(b); err != nil {
				return err
			}
		}
	}
	return nil
}
func writeZIP(files map[string][]byte, comment string) ([]byte, error) {
	if err := validateFileSet(files); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	if err := w.SetComment(comment); err != nil {
		return nil, err
	}
	names := []string{}
	seen := map[string]bool{}
	for _, n := range []string{"update.json", "newindex.json", uuidFile, "settings.cfg", headquartersBackup, headquarters, "senate_missions.sav"} {
		if _, ok := files[n]; ok {
			names = append(names, n)
			seen[n] = true
		}
	}
	for _, n := range sortedNames(files) {
		if !seen[n] {
			names = append(names, n)
		}
	}
	for _, n := range names {
		h := &zip.FileHeader{Name: n, Method: zip.Deflate}
		h.SetMode(0600)
		h.SetModTime(time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC))
		f, err := w.CreateHeader(h)
		if err != nil {
			return nil, err
		}
		if _, err = f.Write(files[n]); err != nil {
			return nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	if out.Len() > MaxArchiveSize {
		return nil, errors.New("存档包过大")
	}
	return out.Bytes(), nil
}
