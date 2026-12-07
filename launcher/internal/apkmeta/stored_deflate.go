package apkmeta

import (
	"encoding/binary"
	"errors"
	"io"
	"sort"
)

// GameApkArchive.write uses Java Deflater.NO_COMPRESSION: DEFLATE framing,
// containing only stored (BTYPE=0) blocks. Index their actual byte ranges, so
// signature verification can seek within a multi-GiB APK without expanding it
// to RAM or another multi-GiB temporary file. This is not a generic inflater.
const maxStoredBlocks = 262144

type storedBlock struct{ logical, physical, length int64 }
type storedDeflateReader struct {
	source io.ReaderAt
	size   int64
	blocks []storedBlock
}

func indexStoredDeflate(source io.ReaderAt, start, compressed, expanded int64) (*storedDeflateReader, error) {
	bad := errors.New("此 APKS 的压缩方式不受支持，请使用安装工具直接导出的文件")
	if start < 0 || expanded <= 0 || expanded > maxInnerAPK || compressed < expanded+5 || compressed-expanded > 5*maxStoredBlocks {
		return nil, bad
	}
	r := &storedDeflateReader{source: source, size: expanded}
	position, decoded := int64(0), int64(0)
	for count := 0; count < maxStoredBlocks; count++ {
		if position > compressed-5 {
			return nil, bad
		}
		var header [5]byte
		if _, err := source.ReadAt(header[:], start+position); err != nil {
			return nil, err
		}
		// The producer's padding bits are zero too. Huffman-coded blocks and
		// noncanonical framing are rejected, never delegated to a zip inflater.
		if header[0] != 0 && header[0] != 1 {
			return nil, bad
		}
		length := binary.LittleEndian.Uint16(header[1:])
		complement := binary.LittleEndian.Uint16(header[3:])
		if complement != ^length {
			return nil, bad
		}
		position += 5
		n := int64(length)
		if n > compressed-position || n > expanded-decoded {
			return nil, bad
		}
		if n != 0 {
			r.blocks = append(r.blocks, storedBlock{decoded, start + position, n})
		}
		position += n
		decoded += n
		if header[0] == 1 {
			if position != compressed || decoded != expanded {
				return nil, bad
			}
			return r, nil
		}
	}
	return nil, errors.New("APKS 分块数量过多，请重新生成游戏包")
}

func (r *storedDeflateReader) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("negative APK read offset")
	}
	if len(p) == 0 {
		return 0, nil
	}
	if off >= r.size {
		return 0, io.EOF
	}
	requested := len(p)
	if int64(len(p)) > r.size-off {
		p = p[:r.size-off]
	}
	i := sort.Search(len(r.blocks), func(i int) bool { return r.blocks[i].logical+r.blocks[i].length > off })
	total := 0
	for len(p) > 0 && i < len(r.blocks) {
		block := r.blocks[i]
		within := off - block.logical
		n := int64(len(p))
		if n > block.length-within {
			n = block.length - within
		}
		read, err := r.source.ReadAt(p[:n], block.physical+within)
		total += read
		off += int64(read)
		p = p[read:]
		if err != nil {
			return total, err
		}
		if read != int(n) {
			return total, io.ErrUnexpectedEOF
		}
		i++
	}
	if total != requested {
		return total, io.EOF
	}
	return total, nil
}
