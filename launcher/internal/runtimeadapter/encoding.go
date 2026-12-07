package runtimeadapter

import (
	"encoding/binary"
	"errors"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Console tools may emit UTF-8, BOM-prefixed UTF-16, or the Windows OEM code page.
func decodeCLIOutput(data []byte) (string, error) {
	if len(data) >= 2 && ((data[0] == 0xff && data[1] == 0xfe) || (data[0] == 0xfe && data[1] == 0xff)) {
		if len(data)%2 != 0 {
			return "", errors.New("CLI emitted truncated UTF-16 output")
		}
		units := make([]uint16, (len(data)-2)/2)
		for i := range units {
			if data[0] == 0xff {
				units[i] = binary.LittleEndian.Uint16(data[2+i*2:])
			} else {
				units[i] = binary.BigEndian.Uint16(data[2+i*2:])
			}
		}
		return string(utf16.Decode(units)), nil
	}
	if utf8.Valid(data) {
		return strings.TrimPrefix(string(data), "\ufeff"), nil
	}
	return decodeSystemCodePage(data)
}
