// Package apkmeta reads APK metadata without extracting the application.
//
// Signers are SHA-256 fingerprints of the DER leaf certificates found in APK
// signing containers. Read performs identity extraction, not cryptographic
// verification. Verify separately checks supported v2/v3 signatures and APK
// content integrity; callers must still decide whether they trust the signer.
package apkmeta

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"sort"
	"strings"
)

const (
	maxManifestSize = 16 << 20
	maxCentralSize  = 64 << 20
	maxZipEntries   = 200000
	maxV1Size       = 4 << 20
)

// PartInfo records the hash of one original, authenticated APK in an APKS.
type PartInfo struct {
	Name   string `json:"name"`
	Split  string `json:"split,omitempty"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// Info describes an APK. Empty Signers means no supported signing container
// was found. SigningSchemes identifies the containers inspected; neither field
// is evidence of a valid signature. Signers includes each distinct leaf
// certificate observed across supported schemes, which can differ on rotation.
// Use VerifySigners, not this unverified union, for signer trust decisions.
type Info struct {
	Container       string     `json:"container,omitempty"`
	Parts           []PartInfo `json:"parts,omitempty"`
	Split           string     `json:"split,omitempty"`
	SplitPresent    bool       `json:"splitPresent,omitempty"`
	ConfigForSplit  string     `json:"configForSplit,omitempty"`
	UsesSplits      []string   `json:"usesSplits,omitempty"`
	SplitRequired   bool       `json:"splitRequired,omitempty"`
	RequiresContent bool       `json:"requiresContent,omitempty"`
	crc32           uint32
	Package         string   `json:"package"`
	VersionName     string   `json:"versionName"`
	VersionCode     uint64   `json:"versionCode"`
	MinSDK          uint32   `json:"minSdk"`
	TargetSDK       uint32   `json:"targetSdk"`
	LaunchActivity  string   `json:"launchActivity"`
	ABIs            []string `json:"abis"`
	Bytes           int64    `json:"bytes"`
	SHA256          string   `json:"sha256"`
	Signers         []string `json:"signers"`
	SigningSchemes  []string `json:"signingSchemes"`
}

// Read reads the manifest and signing identities, then hashes the APK using a
// bounded streaming buffer. It does not modify or extract files. ZIP64 and
// multi-disk archives are rejected, as are ambiguous or unsafe ZIP member paths.
func Read(path string) (*Info, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !stat.Mode().IsRegular() {
		return nil, errors.New("APK must be a regular file")
	}
	info, err := readArchive(f, stat.Size())
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if after.Size() != stat.Size() || !after.ModTime().Equal(stat.ModTime()) {
		return nil, errors.New("APK changed while it was being read")
	}
	return info, nil
}

// readArchive reads the actual APK bytes. Stored APKS entries use an isolated
// SectionReader so offsets/signatures remain relative to the inner APK.
func readArchive(f io.ReaderAt, size int64) (*Info, error) {
	dir, err := readDirectory(f, size)
	if err != nil {
		return nil, fmt.Errorf("APK ZIP: %w", err)
	}
	zr, err := zip.NewReader(f, size)
	if err != nil {
		return nil, fmt.Errorf("APK ZIP: %w", err)
	}
	if len(zr.File) != int(dir.entries) || len(zr.File) > maxZipEntries {
		return nil, errors.New("APK ZIP entry count mismatch or limit exceeded")
	}
	seen := make(map[string]bool, len(zr.File))
	abis := make(map[string]bool)
	var manifest *zip.File
	var v1 []*zip.File
	for _, member := range zr.File {
		if !safeZipPath(member.Name) || seen[member.Name] {
			return nil, fmt.Errorf("unsafe or duplicate APK ZIP entry %q", member.Name)
		}
		seen[member.Name] = true
		if member.UncompressedSize64 >= 0xffffffff || member.CompressedSize64 >= 0xffffffff || hasZIP64Extra(member.Extra) {
			return nil, errors.New("ZIP64 APK members are unsupported")
		}
		if member.Flags&1 != 0 {
			return nil, errors.New("encrypted APK ZIP members are unsupported")
		}
		if member.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("APK ZIP symbolic links are unsupported")
		}
		if member.Name == "AndroidManifest.xml" {
			manifest = member
		}
		parts := strings.Split(member.Name, "/")
		if len(parts) >= 3 && parts[0] == "lib" && validABI(parts[1]) && strings.HasSuffix(member.Name, ".so") {
			abis[parts[1]] = true
		}
		upper := strings.ToUpper(member.Name)
		if len(parts) == 2 && parts[0] == "META-INF" && (strings.HasSuffix(upper, ".RSA") || strings.HasSuffix(upper, ".DSA") || strings.HasSuffix(upper, ".EC")) {
			if len(v1) >= 32 {
				return nil, errors.New("too many APK v1 signature containers")
			}
			v1 = append(v1, member)
		}
	}
	if manifest == nil {
		return nil, errors.New("APK has no AndroidManifest.xml")
	}
	data, err := readMember(manifest, maxManifestSize)
	if err != nil {
		return nil, fmt.Errorf("APK manifest: %w", err)
	}
	info, err := parseManifest(data)
	if err != nil {
		return nil, fmt.Errorf("APK manifest: %w", err)
	}
	info.RequiresContent = seen["assets/crownless/split2930.sha256"]
	info.Signers, info.SigningSchemes, err = readSigningBlock(f, dir.offset)
	if err != nil {
		return nil, fmt.Errorf("APK signing block: %w", err)
	}
	// A v2/v3 identity is sufficient for metadata inspection. V1 may contain
	// other certificate chains and is not used to supplement newer schemes.
	if len(info.SigningSchemes) == 0 {
		for _, member := range v1 {
			container, err := readMember(member, maxV1Size)
			if err != nil {
				return nil, fmt.Errorf("APK v1 signature %s: %w", member.Name, err)
			}
			fingerprints, err := readPKCS7(container)
			if err != nil {
				return nil, fmt.Errorf("APK v1 identity extraction %s: %w", member.Name, err)
			}
			info.Signers = append(info.Signers, fingerprints...)
		}
		if len(v1) > 0 {
			info.SigningSchemes = []string{"v1"}
		}
	}
	info.Signers = uniqueSorted(info.Signers)
	for abi := range abis {
		info.ABIs = append(info.ABIs, abi)
	}
	sort.Strings(info.ABIs)
	h := sha256.New()
	crc := crc32.NewIEEE()
	n, err := io.CopyBuffer(io.MultiWriter(h, crc), io.NewSectionReader(f, 0, size), make([]byte, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("hash APK: %w", err)
	}
	if n != size {
		return nil, errors.New("APK size changed while reading")
	}
	info.Bytes = n
	info.SHA256 = hex.EncodeToString(h.Sum(nil))
	info.crc32 = crc.Sum32()
	return info, nil
}

type directory struct {
	offset     int64
	entries    uint16
	eocdOffset int64
	eocd       []byte
}

func readDirectory(r io.ReaderAt, size int64) (directory, error) {
	var result directory
	if size < 22 {
		return result, errors.New("truncated ZIP end record")
	}
	n := int64(22 + 65535)
	if n > size {
		n = size
	}
	tail := make([]byte, int(n))
	if _, err := r.ReadAt(tail, size-n); err != nil {
		return result, err
	}
	for i := len(tail) - 22; i >= 0; i-- {
		b := tail[i:]
		if binary.LittleEndian.Uint32(b) != 0x06054b50 || int(binary.LittleEndian.Uint16(b[20:])) != len(b)-22 {
			continue
		}
		if binary.LittleEndian.Uint16(b[4:]) != 0 || binary.LittleEndian.Uint16(b[6:]) != 0 || binary.LittleEndian.Uint16(b[8:]) != binary.LittleEndian.Uint16(b[10:]) {
			return result, errors.New("multi-disk ZIP is unsupported")
		}
		count := binary.LittleEndian.Uint16(b[10:])
		cdSize := binary.LittleEndian.Uint32(b[12:])
		offset := binary.LittleEndian.Uint32(b[16:])
		if count == 0xffff || cdSize == 0xffffffff || offset == 0xffffffff {
			return result, errors.New("ZIP64 APK is unsupported")
		}
		if cdSize > maxCentralSize || uint64(count)*46 > uint64(cdSize) || int64(offset)+int64(cdSize) != size-n+int64(i) {
			return result, errors.New("invalid or oversized ZIP central directory")
		}
		return directory{offset: int64(offset), entries: count, eocdOffset: size - n + int64(i), eocd: b}, nil
	}
	return result, errors.New("ZIP end record not found")
}

func safeZipPath(name string) bool {
	if name == "" || strings.ContainsAny(name, "\\\x00:") || strings.HasPrefix(name, "/") {
		return false
	}
	trimmed := strings.TrimSuffix(name, "/")
	for _, part := range strings.Split(trimmed, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func validABI(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func readMember(f *zip.File, limit int64) ([]byte, error) {
	if f.UncompressedSize64 > uint64(limit) {
		return nil, errors.New("decompressed member exceeds size limit")
	}
	r, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit || uint64(len(data)) != f.UncompressedSize64 {
		return nil, errors.New("invalid decompressed member size")
	}
	return data, nil
}

func uniqueSorted(values []string) []string {
	set := make(map[string]bool, len(values))
	for _, value := range values {
		set[value] = true
	}
	result := make([]string, 0, len(set))
	for value := range set {
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

func hasZIP64Extra(extra []byte) bool {
	for len(extra) >= 4 {
		id, size := binary.LittleEndian.Uint16(extra), int(binary.LittleEndian.Uint16(extra[2:]))
		if id == 1 {
			return true
		}
		if size > len(extra)-4 {
			return false
		}
		extra = extra[4+size:]
	}
	return false
}
