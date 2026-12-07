package apkmeta

import (
	"encoding/binary"
	"testing"
	"unicode/utf16"
)

func appendU32(b []byte, n uint32) []byte {
	var value [4]byte
	binary.LittleEndian.PutUint32(value[:], n)
	return append(b, value[:]...)
}

func chunk(kind uint16, header int, payload []byte) []byte {
	b := make([]byte, header)
	binary.LittleEndian.PutUint16(b, kind)
	binary.LittleEndian.PutUint16(b[2:], uint16(header))
	binary.LittleEndian.PutUint32(b[4:], uint32(header+len(payload)))
	return append(b, payload...)
}

func testStringPool(strings []string, useUTF8 bool) []byte {
	var offsets, data []byte
	for _, s := range strings {
		offsets = appendU32(offsets, uint32(len(data)))
		units := utf16.Encode([]rune(s))
		if useUTF8 {
			data = append(data, byte(len(units)), byte(len(s)))
			data = append(data, []byte(s)...)
			data = append(data, 0)
		} else {
			data = append(data, byte(len(units)), byte(len(units)>>8))
			for _, n := range units {
				data = append(data, byte(n), byte(n>>8))
			}
			data = append(data, 0, 0)
		}
	}
	for len(data)%4 != 0 {
		data = append(data, 0)
	}
	b := chunk(1, 28, append(offsets, data...))
	binary.LittleEndian.PutUint32(b[8:], uint32(len(strings)))
	if useUTF8 {
		binary.LittleEndian.PutUint32(b[16:], 0x100)
	}
	binary.LittleEndian.PutUint32(b[20:], uint32(28+len(offsets)))
	return b
}

type binaryAttr struct {
	ns, name uint32
	kind     byte
	value    uint32
}

func testStart(name uint32, attrs ...binaryAttr) []byte {
	ext := make([]byte, 20)
	binary.LittleEndian.PutUint32(ext, noString)
	binary.LittleEndian.PutUint32(ext[4:], name)
	binary.LittleEndian.PutUint16(ext[8:], 20)
	binary.LittleEndian.PutUint16(ext[10:], 20)
	binary.LittleEndian.PutUint16(ext[12:], uint16(len(attrs)))
	for _, a := range attrs {
		ext = appendU32(ext, a.ns)
		ext = appendU32(ext, a.name)
		ext = appendU32(ext, noString)
		ext = append(ext, 8, 0, 0, a.kind)
		ext = appendU32(ext, a.value)
	}
	return chunk(0x0102, 16, ext)
}

func testEnd(name uint32) []byte {
	return chunk(0x0103, 16, appendU32(appendU32(nil, noString), name))
}

func testBinaryManifest(useUTF8 bool) []byte {
	values := []string{"manifest", "package", "com.example.game", "versionName", "2.9.6", "versionCode", "uses-sdk", "minSdkVersion", "targetSdkVersion", "application", "activity", "name", ".Game", "intent-filter", "action", "android.intent.action.MAIN", "category", "android.intent.category.LAUNCHER", androidNS, "android", "汉字😀"}
	payload := testStringPool(values, useUTF8)
	payload = append(payload, chunk(0x0100, 16, appendU32(appendU32(nil, 19), 18))...)
	payload = append(payload, testStart(0, binaryAttr{noString, 1, 3, 2}, binaryAttr{18, 3, 3, 4}, binaryAttr{18, 5, 0x10, 189})...)
	payload = append(payload, testStart(6, binaryAttr{18, 7, 0x10, 21}, binaryAttr{18, 8, 0x10, 34})...)
	payload = append(payload, testEnd(6)...)
	payload = append(payload, testStart(9)...)
	payload = append(payload, testStart(10, binaryAttr{18, 11, 3, 12})...)
	payload = append(payload, testStart(13)...)
	payload = append(payload, testStart(14, binaryAttr{18, 11, 3, 15})...)
	payload = append(payload, testEnd(14)...)
	payload = append(payload, testStart(16, binaryAttr{18, 11, 3, 17})...)
	payload = append(payload, testEnd(16)...)
	for _, name := range []uint32{13, 10, 9, 0} {
		payload = append(payload, testEnd(name)...)
	}
	payload = append(payload, chunk(0x0101, 16, appendU32(appendU32(nil, 19), 18))...)
	return chunk(3, 8, payload)
}

func TestBinaryManifestBothStringEncodings(t *testing.T) {
	for _, useUTF8 := range []bool{true, false} {
		data := testBinaryManifest(useUTF8)
		info, err := parseManifest(data)
		if err != nil {
			t.Fatal(err)
		}
		if info.Package != "com.example.game" || info.VersionName != "2.9.6" || info.VersionCode != 189 || info.MinSDK != 21 || info.TargetSDK != 34 || info.LaunchActivity != "com.example.game.Game" {
			t.Fatalf("unexpected binary metadata: %+v", info)
		}
		for n := 0; n < len(data); n++ {
			if _, err := parseManifest(data[:n]); err == nil {
				t.Fatalf("accepted truncated binary manifest at byte %d", n)
			}
		}
	}
}

func TestBinaryManifestRejectsLengthAndIndexAttacks(t *testing.T) {
	base := testBinaryManifest(true)
	firstElement := 8 + int(u32(base[12:])) + 24
	for _, mutate := range []func([]byte){
		func(b []byte) { binary.LittleEndian.PutUint32(b[12:], 0xffffffff) },
		func(b []byte) { binary.LittleEndian.PutUint32(b[16:], 0xffffffff) },
		func(b []byte) { binary.LittleEndian.PutUint32(b[36:], 0xffffffff) },
		func(b []byte) { binary.LittleEndian.PutUint32(b[firstElement+20:], 0xfffffffe) },
		func(b []byte) { binary.LittleEndian.PutUint16(b[firstElement+24:], 0xffff) },
		func(b []byte) { binary.LittleEndian.PutUint16(b[firstElement+28:], 0xffff) },
		func(b []byte) { binary.LittleEndian.PutUint32(b[len(b)-4:], 1) },
	} {
		data := append([]byte(nil), base...)
		mutate(data)
		if _, err := parseManifest(data); err == nil {
			t.Fatal("accepted malformed binary manifest")
		}
	}
}

func TestStringPoolRejectsInvalidUTF(t *testing.T) {
	for _, data := range [][]byte{{1, 1, 0xff, 0}, {2, 1, 'a', 0}, {1, 1, 'a'}, {0x80}} {
		if _, err := poolUTF8(data); err == nil {
			t.Fatalf("accepted malformed UTF-8 string %x", data)
		}
	}
	for _, data := range [][]byte{{1, 0, 0, 0xd8, 0, 0}, {1, 0, 0, 0xdc, 0, 0}, {0xff, 0xff, 0xff, 0xff}, {0}} {
		if _, err := poolUTF16(data); err == nil {
			t.Fatalf("accepted malformed UTF-16 string %x", data)
		}
	}
}

func FuzzManifest(f *testing.F) {
	f.Add([]byte(textManifest))
	f.Add(testBinaryManifest(true))
	f.Add(testBinaryManifest(false))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) { _, _ = parseManifest(data) })
}
