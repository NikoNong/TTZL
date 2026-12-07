package apkmeta

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// Only the reviewed Crownless base + asset split is supported. This is NOT a
// bundletool device-selection implementation. A .apks extension alone conveys
// no trust; both original APK byte streams must pass authenticated verification.
const ContentSplit = "crownless_content"
const MaxSetBytes int64 = 8 << 30
const maxInnerAPK = 0xfffffffe

// ReadSet verifies the supported stored or Android DEFLATE-0 package, including
// both APK contents/signers. It streams indexed member bytes, never expands
// arbitrary ZIP paths or creates a second on-disk copy of each huge asset APK.
// Launch callers must use a private snapshot, held until the runtime exits.
func ReadSet(path string) (*Info, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || before.Size() <= 0 || before.Size() > MaxSetBytes {
		return nil, errors.New("成套游戏包大小无效，最多支持 8 GB")
	}
	info, err := readSet(f, before.Size())
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	if err != nil {
		return nil, err
	}
	current, err := os.Stat(path)
	if err != nil || !os.SameFile(before, current) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) || current.Size() != after.Size() || !current.ModTime().Equal(after.ModTime()) {
		return nil, errors.New("检查时游戏包发生了变化，请复制完成后重新导入")
	}
	return info, nil
}

func readSet(r io.ReaderAt, size int64) (*Info, error) {
	central, err := setCentralOffset(r, size)
	if err != nil {
		return nil, fmt.Errorf("成套游戏包格式不正确：%w", err)
	}
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return nil, err
	}
	if len(zr.File) != 2 {
		return nil, errors.New("请选择包含游戏主包和资源包的完整 APKS")
	}
	files := make(map[string]*zip.File, 2)
	for _, f := range zr.File {
		if f.Name != "base.apk" && f.Name != "crownless_content.apk" && f.Name != "split_crownless_content.apk" {
			return nil, errors.New("此 APKS 包含不支持的文件或设备变体，请使用专门打包的电脑版 APKS")
		}
		if files[f.Name] != nil {
			return nil, errors.New("成套游戏包内有重名文件")
		}
		files[f.Name] = f
		if !f.Mode().IsRegular() || (f.Method != zip.Store && f.Method != zip.Deflate) || f.Flags & ^uint16(0x808) != 0 {
			return nil, errors.New("APKS 不支持加密、链接或这种压缩格式")
		}
		if f.UncompressedSize64 == 0 || f.UncompressedSize64 > maxInnerAPK || f.CompressedSize64 > maxInnerAPK+5*maxStoredBlocks || len(f.Extra) > 4096 {
			return nil, errors.New("APKS 内的 APK 大小或格式不受支持")
		}
	}
	splitName := "crownless_content.apk"
	if files["split_crownless_content.apk"] != nil {
		splitName = "split_crownless_content.apk"
	}
	if files["base.apk"] == nil || files[splitName] == nil {
		return nil, errors.New("成套游戏包缺少主包或资源包")
	}
	// The desktop ZIP64 packer also uses Android's split filename with STORED
	// bytes. Both APKs must use one codec; DEFLATE-0 remains Android-layout only.
	method := files["base.apk"].Method
	if method == zip.Deflate && splitName != "split_crownless_content.apk" {
		return nil, errors.New("此 APKS 格式不受支持，请使用安装工具导出的文件或下载页的电脑游戏包")
	}
	for _, f := range files {
		if f.Method != method || (method == zip.Store && f.CompressedSize64 != f.UncompressedSize64) {
			return nil, errors.New("此 APKS 格式不受支持，请使用安装工具导出的文件或下载页的电脑游戏包")
		}
	}
	// Match local headers and byte ranges too: Go and Lunaria must see precisely
	// the same two members, not different interpretations of an ambiguous ZIP.
	if err := checkSetLocalHeaders(r, files, central); err != nil {
		return nil, err
	}
	var parts []PartInfo
	var base *Info
	var boundSplitHash string
	var expanded uint64
	for _, name := range []string{"base.apk", splitName} {
		f := files[name]
		offset, err := f.DataOffset()
		if err != nil {
			return nil, err
		}
		var source io.ReaderAt = io.NewSectionReader(r, offset, int64(f.UncompressedSize64))
		if f.Method == zip.Deflate {
			source, err = indexStoredDeflate(r, offset, int64(f.CompressedSize64), int64(f.UncompressedSize64))
			if err != nil {
				return nil, fmt.Errorf("无法读取 %s：%w", name, err)
			}
		}
		section := io.NewSectionReader(source, 0, int64(f.UncompressedSize64))
		if _, err := readDirectory(section, section.Size()); err != nil {
			return nil, fmt.Errorf("无法读取 %s：%w", name, err)
		}
		inner, err := zip.NewReader(section, section.Size())
		if err != nil {
			return nil, err
		}
		for _, member := range inner.File {
			if member.UncompressedSize64 > 16<<30 || expanded > (16<<30)-member.UncompressedSize64 {
				return nil, errors.New("游戏包解压后的内容超过 16 GB，暂不支持")
			}
			expanded += member.UncompressedSize64
			if member.Method != zip.Store && member.Method != zip.Deflate {
				return nil, errors.New("游戏包内含不支持的压缩格式")
			}
			if member.CompressedSize64 <= maxInnerAPK && member.UncompressedSize64 > member.CompressedSize64*1000+(1<<20) {
				return nil, errors.New("游戏包内有异常压缩文件，请重新生成游戏包")
			}
		}
		meta, err := readArchive(section, section.Size())
		if err != nil {
			return nil, fmt.Errorf("无法读取 %s：%w", name, err)
		}
		if meta.crc32 != f.CRC32 {
			return nil, fmt.Errorf("%s 校验值不符，请重新复制游戏包", name)
		}
		meta.Signers, err = verifyAPKSigners(section, section.Size())
		if err != nil {
			return nil, fmt.Errorf("%s 签名校验失败：%w", name, err)
		}
		if len(meta.Signers) == 0 {
			return nil, fmt.Errorf("%s 没有有效签名", name)
		}
		if meta.Package != "com.easytech.androidttzldomesday.ew6u3" || meta.ConfigForSplit != "" {
			return nil, errors.New("这份 APKS 不是受支持的 Crownless 游戏组合")
		}
		if name == "base.apk" {
			if meta.SplitPresent || meta.LaunchActivity == "" {
				return nil, errors.New("base.apk 不是完整的游戏主包")
			}
			for _, dep := range meta.UsesSplits {
				if dep != ContentSplit {
					return nil, errors.New("主包还需要其他资源包，此组合暂不支持")
				}
			}
			base = meta
			for _, member := range inner.File {
				if member.Name == "assets/crownless/split2930.sha256" {
					value, err := readMember(member, 65)
					if err != nil || len(value) != 65 || value[64] != '\n' {
						return nil, errors.New("主包里的资源包登记无效，请重新生成游戏包")
					}
					for _, c := range value[:64] {
						if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
							return nil, errors.New("主包里的资源包校验值无效")
						}
					}
					boundSplitHash = string(value[:64])
				}
			}
		} else {
			if !meta.SplitPresent || meta.Split != ContentSplit || len(meta.UsesSplits) != 0 || meta.LaunchActivity != "" || len(meta.ABIs) != 0 {
				return nil, errors.New("资源包不是 crownless_content，或包含不支持的组合")
			}
			if meta.Package != base.Package || meta.VersionCode != base.VersionCode || strings.Join(meta.Signers, ",") != strings.Join(base.Signers, ",") {
				return nil, errors.New("主包和资源包的版本或签名不一致，请导入同一次生成的完整 APKS")
			}
			if boundSplitHash != "" && boundSplitHash != meta.SHA256 {
				return nil, errors.New("资源包与主包登记的内容不一致，请导入同一次生成的完整 APKS")
			}
			// Reviewed content is assets/resources only; executable feature splits
			// need separate runtime review instead of being silently accepted here.
			for _, member := range inner.File {
				if strings.HasPrefix(member.Name, "lib/") || strings.HasSuffix(strings.ToLower(member.Name), ".dex") {
					return nil, errors.New("资源包包含额外程序代码，此组合暂不支持")
				}
			}
		}
		parts = append(parts, PartInfo{Name: name, Split: meta.Split, Bytes: meta.Bytes, SHA256: meta.SHA256})
	}
	h := sha256.New()
	n, err := io.CopyBuffer(h, io.NewSectionReader(r, 0, size), make([]byte, 1<<20))
	if err != nil || n != size {
		return nil, errors.New("无法完整读取 APKS")
	}
	base.Container, base.Parts = "apks", parts
	base.Bytes, base.SHA256 = size, hex.EncodeToString(h.Sum(nil))
	return base, nil
}

// Preflight bounded outer ZIP metadata before archive/zip allocates the member
// list. Outer ZIP64 is allowed; inner APKs remain strictly ZIP32.
func setCentralOffset(r io.ReaderAt, size int64) (int64, error) {
	if size < 22 || size > MaxSetBytes {
		return 0, errors.New("ZIP 大小无效")
	}
	n := int64(22 + 65535)
	if n > size {
		n = size
	}
	tail := make([]byte, int(n))
	if _, err := r.ReadAt(tail, size-n); err != nil {
		return 0, err
	}
	for i := len(tail) - 22; i >= 0; i-- {
		b := tail[i:]
		if u32(b) != 0x06054b50 || int(binary.LittleEndian.Uint16(b[20:])) != len(b)-22 {
			continue
		}
		if u32(b[4:]) != 0 {
			return 0, errors.New("不支持分卷 ZIP")
		}
		eocd := size - n + int64(i)
		count := uint64(binary.LittleEndian.Uint16(b[10:]))
		cdSize, offset := uint64(u32(b[12:])), uint64(u32(b[16:]))
		end := uint64(eocd)
		var locator [20]byte
		if eocd >= 20 {
			if _, err := r.ReadAt(locator[:], eocd-20); err != nil {
				return 0, err
			}
		}
		if u32(locator[:]) == 0x07064b50 {
			z64off := binary.LittleEndian.Uint64(locator[8:])
			if u32(locator[4:]) != 0 || u32(locator[16:]) != 1 || z64off > uint64(eocd) || z64off+56 != uint64(eocd-20) {
				return 0, errors.New("ZIP64 目录无效")
			}
			var rec [56]byte
			if _, err := r.ReadAt(rec[:], int64(z64off)); err != nil {
				return 0, err
			}
			if u32(rec[:]) != 0x06064b50 || binary.LittleEndian.Uint64(rec[4:]) != 44 || u32(rec[16:]) != 0 || u32(rec[20:]) != 0 {
				return 0, errors.New("ZIP64 目录无效")
			}
			actualCount, actualSize, actualOffset := binary.LittleEndian.Uint64(rec[32:]), binary.LittleEndian.Uint64(rec[40:]), binary.LittleEndian.Uint64(rec[48:])
			if binary.LittleEndian.Uint64(rec[24:]) != actualCount || (count != 0xffff && count != actualCount) || (cdSize != 0xffffffff && cdSize != actualSize) || (offset != 0xffffffff && offset != actualOffset) {
				return 0, errors.New("ZIP64 目录不一致")
			}
			count, cdSize, offset, end = actualCount, actualSize, actualOffset, z64off
		} else if count == 0xffff || cdSize == 0xffffffff || offset == 0xffffffff {
			return 0, errors.New("ZIP64 目录缺失")
		}
		diskCount := uint64(binary.LittleEndian.Uint16(b[8:]))
		if (diskCount != count && diskCount != 0xffff) || count != 2 || cdSize > 64<<10 || cdSize < 92 || offset > end || cdSize != end-offset {
			return 0, errors.New("APKS 只能包含一个主包和一个资源包")
		}
		return int64(offset), nil
	}
	return 0, errors.New("ZIP 目录缺失")
}

func checkSetLocalHeaders(r io.ReaderAt, files map[string]*zip.File, central int64) error {
	bad := errors.New("APKS 文件目录与实际内容不一致，请重新打包")
	pos := int64(0)
	seen := map[string]bool{}
	for range files {
		var h [30]byte
		if _, err := r.ReadAt(h[:], pos); err != nil {
			return bad
		}
		nameLen, extraLen := int(binary.LittleEndian.Uint16(h[26:])), int(binary.LittleEndian.Uint16(h[28:]))
		if u32(h[:]) != 0x04034b50 || nameLen < 1 || nameLen > 64 || extraLen > 4096 {
			return bad
		}
		names := make([]byte, nameLen+extraLen)
		if _, err := r.ReadAt(names, pos+30); err != nil {
			return bad
		}
		name := string(names[:nameLen])
		f := files[name]
		if f == nil || seen[name] || f.Flags != binary.LittleEndian.Uint16(h[6:]) || f.Method != binary.LittleEndian.Uint16(h[8:]) {
			return bad
		}
		seen[name] = true
		actualOffset, err := f.DataOffset()
		dataOffset := pos + 30 + int64(len(names))
		if err != nil || actualOffset != dataOffset || dataOffset > central || int64(f.CompressedSize64) > central-dataOffset {
			return bad
		}
		wide := u32(h[18:]) == 0xffffffff || u32(h[22:]) == 0xffffffff
		if f.Flags&8 == 0 {
			compressed, expanded := uint64(u32(h[18:])), uint64(u32(h[22:]))
			if wide {
				if compressed != 0xffffffff || expanded != 0xffffffff {
					return bad
				}
				found := false
				for extra := names[nameLen:]; len(extra) >= 4; {
					id, n := binary.LittleEndian.Uint16(extra), int(binary.LittleEndian.Uint16(extra[2:]))
					if n > len(extra)-4 {
						return bad
					}
					if id == 1 {
						if found || n != 16 {
							return bad
						}
						found = true
						expanded, compressed = binary.LittleEndian.Uint64(extra[4:]), binary.LittleEndian.Uint64(extra[12:])
					}
					extra = extra[4+n:]
				}
				if !found {
					return bad
				}
			}
			if u32(h[14:]) != f.CRC32 || compressed != f.CompressedSize64 || expanded != f.UncompressedSize64 {
				return bad
			}
		}
		pos = dataOffset + int64(f.CompressedSize64)
		if f.Flags&8 != 0 {
			n := 16
			if wide || f.CompressedSize64 >= 0xffffffff || f.UncompressedSize64 >= 0xffffffff {
				n = 24
			}
			d := make([]byte, n)
			if pos+int64(n) > central {
				return bad
			}
			if _, err := r.ReadAt(d, pos); err != nil {
				return bad
			}
			if u32(d) != 0x08074b50 || u32(d[4:]) != f.CRC32 {
				return bad
			}
			compressed, expanded := uint64(u32(d[8:])), uint64(u32(d[12:]))
			if n == 24 {
				compressed, expanded = binary.LittleEndian.Uint64(d[8:]), binary.LittleEndian.Uint64(d[16:])
			}
			if compressed != f.CompressedSize64 || expanded != f.UncompressedSize64 {
				return bad
			}
			pos += int64(n)
		}
	}
	if pos != central {
		return bad
	}
	return nil
}
