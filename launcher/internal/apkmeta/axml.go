package apkmeta

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"
)

const noString = uint32(0xffffffff)

func parseAXML(data []byte, state *manifestState) error {
	if len(data) < 8 || u16(data[2:]) != 8 || uint64(u32(data[4:])) != uint64(len(data)) {
		return errors.New("invalid binary XML header")
	}
	var pool []string
	poolSeen := false
	resourceMapSeen := false
	var namespaces [][2]uint32
	chunks := 0
	for offset := 8; offset < len(data); {
		chunks++
		if chunks > 200000 || len(data)-offset < 8 {
			return errors.New("truncated or excessive binary XML chunks")
		}
		chunk := data[offset:]
		kind, header, size := u16(chunk), int(u16(chunk[2:])), uint64(u32(chunk[4:]))
		if header < 8 || size < uint64(header) || size > uint64(len(chunk)) {
			return errors.New("invalid binary XML chunk bounds")
		}
		chunk = chunk[:int(size)]
		if kind != 0x0001 && !poolSeen {
			return errors.New("binary XML string pool must precede nodes")
		}
		switch kind {
		case 0x0001:
			if poolSeen || len(state.stack) != 0 {
				return errors.New("duplicate or misplaced binary XML string pool")
			}
			var err error
			pool, err = parseStringPool(chunk, header)
			if err != nil {
				return err
			}
			poolSeen = true
		case 0x0180:
			if resourceMapSeen || state.rootSeen || header != 8 || (len(chunk)-header)%4 != 0 || (len(chunk)-header)/4 > len(pool) {
				return errors.New("invalid binary XML resource map")
			}
			resourceMapSeen = true
		case 0x0100, 0x0101:
			if header < 16 || len(chunk)-header != 8 {
				return errors.New("invalid binary XML namespace node")
			}
			pair := [2]uint32{u32(chunk[header:]), u32(chunk[header+4:])}
			if _, err := poolString(pool, pair[0], true); err != nil {
				return err
			}
			if _, err := poolString(pool, pair[1], false); err != nil {
				return err
			}
			if kind == 0x0100 {
				if len(namespaces) >= 256 {
					return errors.New("too many binary XML namespaces")
				}
				namespaces = append(namespaces, pair)
			} else {
				if len(namespaces) == 0 || namespaces[len(namespaces)-1] != pair {
					return errors.New("mismatched binary XML namespace end")
				}
				namespaces = namespaces[:len(namespaces)-1]
			}
		case 0x0102:
			if header < 16 || len(chunk)-header < 20 {
				return errors.New("truncated binary XML start element")
			}
			ext := chunk[header:]
			name, err := binaryElementName(pool, ext)
			if err != nil {
				return err
			}
			attrStart, attrSize, count := int(u16(ext[8:])), int(u16(ext[10:])), int(u16(ext[12:]))
			if count > 1024 || attrStart < 20 || attrSize < 20 || attrStart > len(ext) || uint64(count)*uint64(attrSize) > uint64(len(ext)-attrStart) {
				return errors.New("invalid binary XML attribute bounds")
			}
			if int(u16(ext[14:])) > count || int(u16(ext[16:])) > count || int(u16(ext[18:])) > count {
				return errors.New("invalid binary XML special attribute index")
			}
			attrs := make([]attribute, 0, count)
			for i := 0; i < count; i++ {
				b := ext[attrStart+i*attrSize : attrStart+(i+1)*attrSize]
				attrName, err := binaryElementName(pool, b)
				if err != nil {
					return err
				}
				if u16(b[12:]) != 8 || b[14] != 0 {
					return errors.New("invalid binary XML typed attribute")
				}
				value, err := attributeValue(pool, u32(b[8:]), b[15], u32(b[16:]))
				if err != nil {
					return err
				}
				attrs = append(attrs, attribute{attrName.namespace, attrName.name, value})
			}
			if err := state.start(name, attrs); err != nil {
				return err
			}
		case 0x0103:
			if header < 16 || len(chunk)-header != 8 {
				return errors.New("invalid binary XML end element")
			}
			name, err := binaryElementName(pool, chunk[header:])
			if err != nil {
				return err
			}
			if err := state.end(name); err != nil {
				return err
			}
		case 0x0104:
			if header < 16 || len(chunk)-header != 12 || len(state.stack) == 0 {
				return errors.New("invalid binary XML text node")
			}
			if _, err := poolString(pool, u32(chunk[header:]), false); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported binary XML chunk 0x%04x", kind)
		}
		offset += int(size)
	}
	if len(namespaces) != 0 {
		return errors.New("unclosed binary XML namespaces")
	}
	return nil
}

func binaryElementName(pool []string, data []byte) (elementName, error) {
	namespace, err := poolString(pool, u32(data), true)
	if err != nil {
		return elementName{}, err
	}
	name, err := poolString(pool, u32(data[4:]), false)
	if err != nil || name == "" {
		return elementName{}, errors.New("invalid binary XML element or attribute name")
	}
	return elementName{namespace, name}, nil
}

func poolString(pool []string, index uint32, optional bool) (string, error) {
	if optional && index == noString {
		return "", nil
	}
	if uint64(index) >= uint64(len(pool)) {
		return "", errors.New("binary XML string index is out of bounds")
	}
	return pool[index], nil
}

func attributeValue(pool []string, raw uint32, kind byte, value uint32) (string, error) {
	if raw != noString {
		return poolString(pool, raw, false)
	}
	switch kind {
	case 0x03:
		return poolString(pool, value, false)
	case 0x10, 0x11:
		return strconv.FormatUint(uint64(value), 10), nil
	case 0x12:
		return strconv.FormatBool(value != 0), nil
	case 0x00:
		return "", nil
	default:
		// Resource references and non-integer types are retained as explicit
		// values; required numeric fields will report that they cannot resolve it.
		return fmt.Sprintf("@type%02x:0x%08x", kind, value), nil
	}
}

func parseStringPool(chunk []byte, header int) ([]string, error) {
	if header < 28 || len(chunk) < header {
		return nil, errors.New("invalid binary XML string pool header")
	}
	count, styleCount := uint64(u32(chunk[8:])), uint64(u32(chunk[12:]))
	flags, start, stylesStart := u32(chunk[16:]), uint64(u32(chunk[20:])), uint64(u32(chunk[24:]))
	if count > 65536 || styleCount > 65536 || uint64(header)+(count+styleCount)*4 > uint64(len(chunk)) || start < uint64(header)+(count+styleCount)*4 || start > uint64(len(chunk)) {
		return nil, errors.New("invalid or oversized binary XML string pool")
	}
	end := uint64(len(chunk))
	if stylesStart != 0 {
		if stylesStart < start || stylesStart > end {
			return nil, errors.New("invalid binary XML style data bounds")
		}
		end = stylesStart
	} else if styleCount != 0 {
		return nil, errors.New("binary XML style offsets have no style data")
	}
	pool := make([]string, int(count))
	cached := make(map[uint32]string)
	total := 0
	for i := range pool {
		offset := u32(chunk[header+i*4:])
		if value, found := cached[offset]; found {
			pool[i] = value
			continue
		}
		if uint64(offset) >= end-start {
			return nil, errors.New("binary XML string offset is out of bounds")
		}
		data := chunk[int(start+uint64(offset)):int(end)]
		var value string
		var err error
		if flags&0x100 != 0 {
			value, err = poolUTF8(data)
		} else {
			value, err = poolUTF16(data)
		}
		if err != nil {
			return nil, err
		}
		total += len(value)
		if total > 32<<20 {
			return nil, errors.New("decoded binary XML strings exceed size limit")
		}
		pool[i], cached[offset] = value, value
	}
	return pool, nil
}

func length8(data []byte) (int, int, error) {
	if len(data) == 0 {
		return 0, 0, errors.New("truncated binary XML UTF-8 length")
	}
	if data[0]&0x80 == 0 {
		return int(data[0]), 1, nil
	}
	if len(data) < 2 {
		return 0, 0, errors.New("truncated binary XML UTF-8 length")
	}
	return int(data[0]&0x7f)<<8 | int(data[1]), 2, nil
}

func poolUTF8(data []byte) (string, error) {
	units, n, err := length8(data)
	if err != nil {
		return "", err
	}
	length, m, err := length8(data[n:])
	if err != nil {
		return "", err
	}
	data = data[n+m:]
	if length >= len(data) || data[length] != 0 || !utf8.Valid(data[:length]) {
		return "", errors.New("invalid binary XML UTF-8 string")
	}
	value := string(data[:length])
	actual := 0
	for _, r := range value {
		actual++
		if r > 0xffff {
			actual++
		}
	}
	if actual != units {
		return "", errors.New("binary XML UTF-8 character length mismatch")
	}
	return value, nil
}

func poolUTF16(data []byte) (string, error) {
	if len(data) < 2 {
		return "", errors.New("truncated binary XML UTF-16 length")
	}
	length, prefix := uint64(u16(data)), 2
	if length&0x8000 != 0 {
		if len(data) < 4 {
			return "", errors.New("truncated binary XML UTF-16 length")
		}
		length, prefix = (length&0x7fff)<<16|uint64(u16(data[2:])), 4
	}
	if length > 1<<20 || uint64(prefix)+length*2+2 > uint64(len(data)) {
		return "", errors.New("invalid or oversized binary XML UTF-16 string")
	}
	data = data[prefix:]
	if u16(data[int(length)*2:]) != 0 {
		return "", errors.New("unterminated binary XML UTF-16 string")
	}
	units := make([]uint16, int(length))
	for i := range units {
		units[i] = u16(data[i*2:])
	}
	for i := 0; i < len(units); i++ {
		if units[i] >= 0xd800 && units[i] <= 0xdbff {
			if i+1 >= len(units) || units[i+1] < 0xdc00 || units[i+1] > 0xdfff {
				return "", errors.New("unpaired binary XML UTF-16 surrogate")
			}
			i++
		} else if units[i] >= 0xdc00 && units[i] <= 0xdfff {
			return "", errors.New("unpaired binary XML UTF-16 surrogate")
		}
	}
	return string(utf16.Decode(units)), nil
}

func u16(b []byte) uint16 { return binary.LittleEndian.Uint16(b) }
func u32(b []byte) uint32 { return binary.LittleEndian.Uint32(b) }
