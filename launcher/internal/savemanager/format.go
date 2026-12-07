package savemanager

import (
	"bytes"
	"crypto/md5" // The game's file format uses MD5; this is not an authentication mechanism.
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash/crc32"
	"unicode/utf8"
)

const originalMagic uint32 = 0x45415359
const crownlessMagic uint32 = 0x31535743

func invalidFormat() error      { return errors.New("存档结构或校验无效，原文件未改动") }
func digest(data []byte) string { d := sha256.Sum256(data); return hex.EncodeToString(d[:]) }
func gameMD5(body []byte, domain string) []byte {
	h := md5.New()
	h.Write(body)
	h.Write([]byte(domain))
	return h.Sum(nil)
}
func isHQ(data []byte) bool {
	return len(data) >= 4 && (binary.LittleEndian.Uint32(data) == originalMagic || binary.LittleEndian.Uint32(data) == crownlessMagic)
}
func hqTarget(data []byte) Target {
	if len(data) >= 4 && binary.LittleEndian.Uint32(data) == crownlessMagic {
		return Crownless
	}
	return Original
}
func hqDomain(data []byte) string {
	if hqTarget(data) == Crownless {
		return "crownless1"
	}
	return "ew6android"
}

func checkHQ(data []byte) error {
	if len(data) < 28 || len(data) > MaxFileSize || !isHQ(data) {
		return invalidFormat()
	}
	v := binary.LittleEndian.Uint32(data[4:])
	if v != 1 && v != 115 && v != 117 {
		return errors.New("存档游戏版本不受支持")
	}
	if uint64(binary.LittleEndian.Uint32(data[8:])) != uint64(len(data)-28) || !bytes.Equal(data[12:28], gameMD5(data[28:], hqDomain(data))) {
		return invalidFormat()
	}
	_, err := fields(data[28:])
	return err
}

func rebuildHQ(previous, body []byte, target Target) []byte {
	out := make([]byte, 28+len(body))
	copy(out[:8], previous[:8])
	magic := originalMagic
	domain := "ew6android"
	if target == Crownless {
		magic = crownlessMagic
		domain = "crownless1"
	}
	binary.LittleEndian.PutUint32(out, magic)
	binary.LittleEndian.PutUint32(out[8:], uint32(len(body)))
	copy(out[12:28], gameMD5(body, domain))
	copy(out[28:], body)
	return out
}

func deviceID(hq []byte) (string, error) {
	if err := checkHQ(hq); err != nil {
		return "", err
	}
	fs, err := fields(hq[28:])
	if err != nil {
		return "", err
	}
	f, err := single(fs, 3, 2, false)
	if err != nil {
		return "", err
	}
	if f == nil {
		return "", nil
	}
	if len(f.body) > 4096 || !utf8.Valid(f.body) {
		return "", invalidFormat()
	}
	return string(f.body), nil
}
func withDeviceID(hq []byte, id string) ([]byte, error) {
	fs, err := fields(hq[28:])
	if err != nil {
		return nil, err
	}
	if _, err = single(fs, 3, 2, true); err != nil {
		return nil, err
	}
	return rebuildHQ(hq, replaceFields(fs, 3, [][]byte{encodedBytes(3, []byte(id))}), hqTarget(hq)), nil
}
func uuid(data []byte) string {
	if len(data) < 28 || len(data) > 4096 || binary.LittleEndian.Uint32(data) != 1 {
		return ""
	}
	a, b := uint64(binary.LittleEndian.Uint32(data[4:])), uint64(binary.LittleEndian.Uint32(data[8:]))
	if a == 0 || a+b != uint64(len(data)-28) || !bytes.Equal(data[12:28], gameMD5(data[28:], "androiduuid")) || !utf8.Valid(data[28:28+int(a)]) {
		return ""
	}
	return string(data[28 : 28+int(a)])
}
func sealProfiles(files map[string][]byte) error {
	if b, ok := files[testProfile]; ok && string(b) != testMarker {
		return errors.New("测试存档标记无效，原文件未改动")
	}
	for _, name := range []string{headquarters, headquartersBackup, "other.sav"} {
		if b, ok := files[name]; ok && checkHQ(b) == nil {
			files[name] = rebuildHQ(b, b[28:], Crownless)
		}
	}
	return nil
}
func checkDifficulty(data []byte) error {
	if len(data) != 20 || binary.LittleEndian.Uint32(data) != 0x44323918 || binary.LittleEndian.Uint32(data[4:]) != 1 || binary.LittleEndian.Uint32(data[8:]) > 3 || binary.LittleEndian.Uint32(data[12:]) != 0 || binary.LittleEndian.Uint32(data[16:]) != crc32.ChecksumIEEE(data[:16]) {
		return errors.New("难度设置文件无效，请重新选择难度后再备份")
	}
	return nil
}

func checkManualMeta(data []byte) error {
	if len(data) != 32 || !bytes.Equal(data[:8], []byte{'E', 'W', '6', 'M', 'S', 'V', '1', 0}) {
		return errors.New("手动战局槽位摘要无效，请从游戏重新保存或重新导出")
	}
	schema := binary.LittleEndian.Uint32(data[8:])
	if schema != 2 && schema != 3 {
		return errors.New("手动战局槽位摘要版本不受支持")
	}
	return nil
}

// field.raw is always retained so unknown fields, assets and reward records
// survive a progress merge byte-for-byte, including their original ordering.
type field struct {
	number    int
	wire      byte
	value     uint64
	raw, body []byte
}

func readVarint(data []byte, at *int) (uint64, error) {
	var value uint64
	for shift := uint(0); shift < 64; shift += 7 {
		if *at >= len(data) {
			return 0, invalidFormat()
		}
		v := data[*at]
		*at++
		if shift == 63 && v&254 != 0 {
			return 0, invalidFormat()
		}
		value |= uint64(v&127) << shift
		if v&128 == 0 {
			return value, nil
		}
	}
	return 0, invalidFormat()
}
func fields(data []byte) ([]field, error) {
	out := []field{}
	for at := 0; at < len(data); {
		if len(out) >= 100000 {
			return nil, invalidFormat()
		}
		start := at
		tag, err := readVarint(data, &at)
		if err != nil {
			return nil, err
		}
		n := tag >> 3
		if n < 1 || n > 0x1fffffff {
			return nil, invalidFormat()
		}
		f := field{number: int(n), wire: byte(tag & 7)}
		switch f.wire {
		case 0:
			f.value, err = readVarint(data, &at)
		case 2:
			var size uint64
			size, err = readVarint(data, &at)
			if err == nil {
				if size > uint64(len(data)-at) {
					return nil, invalidFormat()
				}
				f.body = data[at : at+int(size)]
				at += int(size)
			}
		case 1:
			at += 8
		case 5:
			at += 4
		default:
			return nil, invalidFormat()
		}
		if err != nil {
			return nil, err
		}
		if at > len(data) {
			return nil, invalidFormat()
		}
		f.raw = data[start:at]
		out = append(out, f)
	}
	return out, nil
}
func single(fs []field, n int, wire byte, required bool) (*field, error) {
	var found *field
	for i := range fs {
		if fs[i].number == n {
			if found != nil || fs[i].wire != wire {
				return nil, invalidFormat()
			}
			found = &fs[i]
		}
	}
	if found == nil && required {
		return nil, invalidFormat()
	}
	return found, nil
}
func appendVarint(out []byte, v uint64) []byte {
	for v >= 128 {
		out = append(out, byte(v)|128)
		v >>= 7
	}
	return append(out, byte(v))
}
func encodedScalar(n int, v uint64) []byte { return appendVarint(appendVarint(nil, uint64(n)<<3), v) }
func encodedBytes(n int, body []byte) []byte {
	out := appendVarint(nil, uint64(n)<<3|2)
	out = appendVarint(out, uint64(len(body)))
	return append(out, body...)
}
func replaceFields(fs []field, n int, replacement [][]byte) []byte {
	var out []byte
	written := false
	for _, f := range fs {
		if f.number != n {
			out = append(out, f.raw...)
		} else if !written {
			for _, r := range replacement {
				out = append(out, r...)
			}
			written = true
		}
	}
	if !written {
		for _, r := range replacement {
			out = append(out, r...)
		}
	}
	return out
}
func hasProgression(data []byte, depth int) (bool, error) {
	fs, err := fields(data)
	if err != nil {
		return false, err
	}
	for _, f := range fs {
		if depth == 2 && f.number == 5350020 {
			return true, nil
		}
		if f.wire == 2 && (depth == 0 && f.number == 1 || depth == 1 && f.number == 12) {
			has, e := hasProgression(f.body, depth+1)
			if has || e != nil {
				return has, e
			}
		}
	}
	return false, nil
}
