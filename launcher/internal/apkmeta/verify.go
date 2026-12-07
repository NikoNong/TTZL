package apkmeta

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
)

// ErrUnsupportedSignature means verification cannot establish integrity for
// this scheme/feature. Callers must reject it, not fall back to identity/hash
// extraction or a weaker signature scheme.
var ErrUnsupportedSignature = errors.New("unsupported APK signature scheme or feature")

const apkDigestChunk = 1 << 20

// Verify authenticates APK contents against its embedded v2 or v3 signing key.
// It does not establish the author's identity/trust, validate safe extraction,
// or apply Android package/version policy. Use Read for metadata and archive
// checks, and compare trusted signer identities separately. Keep the verified
// file immutable until use: verification cannot protect a later replacement.
//
// Supported: RSA-PSS, RSA PKCS#1 v1.5, and ASN.1 ECDSA with SHA-256/SHA-512;
// multiple v2 signers; one non-rotating v3 signer. All declared signatures are
// checked (stricter than Android's strongest-algorithm selection). V3 takes
// precedence whenever present; invalid/unsupported v3 never falls back to v2.
// SDK bounds are authenticated, not selected against an assumed PC SDK level.
// V1-only, v3.1, v3 multi-signer/rotation, verity and unknown algorithms/features
// are explicitly unsupported. Certificate dates/PKI chains are not evaluated:
// Android app-signing certificates are identities, commonly self-signed.
//
// The APK is read in place, with a 1 MiB content buffer and bounded signature
// metadata; it is never copied or loaded into memory as a whole.
func Verify(path string) error {
	_, err := VerifySigners(path)
	return err
}

// VerifySigners performs the same verification as Verify and returns only the
// authenticated leaf-certificate SHA-256 identities from the chosen scheme.
// Use these for trust/update decisions, NEVER Read's cross-scheme Signers: an
// ignored weaker signing block can contain unauthenticated certificates.
func VerifySigners(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, errors.New("APK must be a regular file")
	}
	identities, err := verifyAPKSigners(f, before.Size())
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return nil, errors.New("APK changed during signature verification")
	}
	return identities, nil
}

func verifyAPK(r io.ReaderAt, size int64) error {
	_, err := verifyAPKSigners(r, size)
	return err
}

func verifyAPKSigners(r io.ReaderAt, size int64) ([]string, error) {
	dir, err := readDirectory(r, size)
	if err != nil {
		return nil, fmt.Errorf("APK ZIP: %w", err)
	}
	// Android rejects a ZIP64 locator immediately before EOCD, including one
	// disguised by otherwise ordinary 32-bit EOCD fields.
	if dir.eocdOffset >= 20 {
		var magic [4]byte
		if _, err := r.ReadAt(magic[:], dir.eocdOffset-20); err != nil {
			return nil, err
		}
		if u32(magic[:]) == 0x07064b50 {
			return nil, fmt.Errorf("%w: ZIP64 APK", ErrUnsupportedSignature)
		}
	}
	block, err := loadSigningBlock(r, dir.offset)
	if err != nil {
		return nil, fmt.Errorf("APK signing block: %w", err)
	}
	if _, present := block.schemes[blockV31]; present {
		return nil, fmt.Errorf("%w: v3.1/SDK-dependent key rotation", ErrUnsupportedSignature)
	}
	scheme := blockV3
	data, present := block.schemes[scheme]
	if !present {
		scheme = blockV2
		data, present = block.schemes[scheme]
	}
	if !present {
		return nil, fmt.Errorf("%w: no v2/v3 signature (unsigned or v1-only APK)", ErrUnsupportedSignature)
	}
	expected, err := verifyScheme(data, scheme, block.schemes)
	if err != nil {
		return nil, fmt.Errorf("APK v%d signature: %w", map[uint32]int{blockV2: 2, blockV3: 3}[scheme], err)
	}
	actual, err := apkContentDigests(r, dir, block.offset, expected)
	if err != nil {
		return nil, fmt.Errorf("APK content digest: %w", err)
	}
	for algorithm, digest := range expected {
		if subtle.ConstantTimeCompare(digest, actual[algorithm]) != 1 {
			return nil, fmt.Errorf("APK content digest mismatch (%s): contents have been modified", algorithm)
		}
	}
	return schemeIdentities(data, scheme)
}

func verifyScheme(data []byte, scheme uint32, present map[uint32][]byte) (map[crypto.Hash][]byte, error) {
	// Reuse the bounded structural parser, including exact SPKI/certificate
	// consistency, signed SDK bounds and the producer's v2 zero-padding rule.
	if _, err := schemeIdentities(data, scheme); err != nil {
		return nil, err
	}
	outer := lengthReader{data}
	list, _ := outer.take() // Already validated by schemeIdentities above.
	signers := lengthReader{list}
	result := make(map[crypto.Hash][]byte)
	for count := 0; len(signers.data) != 0; count++ {
		if count >= 32 {
			return nil, errors.New("too many APK signers for verification")
		}
		if scheme == blockV3 && count != 0 {
			return nil, fmt.Errorf("%w: multiple SDK-dependent v3 signers", ErrUnsupportedSignature)
		}
		blob, _ := signers.take()
		digests, err := verifySigner(blob, scheme, present)
		if err != nil {
			return nil, fmt.Errorf("signer %d: %w", count+1, err)
		}
		for algorithm, digest := range digests {
			previous, found := result[algorithm]
			if found && !bytes.Equal(previous, digest) {
				return nil, errors.New("APK signers disagree on the content digest")
			}
			result[algorithm] = digest
		}
	}
	if len(result) == 0 {
		return nil, errors.New("no authenticated APK content digests")
	}
	return result, nil
}

// verifySigner is called only after schemeIdentities validates every length
// and field. None of these slices can extend beyond the bounded scheme data.
func verifySigner(blob []byte, scheme uint32, present map[uint32][]byte) (map[crypto.Hash][]byte, error) {
	signer := lengthReader{blob}
	signedData, _ := signer.take()
	if scheme == blockV3 {
		min, _ := signer.number()
		max, _ := signer.number()
		// Some valid producers use the app's minSdk (e.g. 24) here even
		// though v3 itself is used only on Android 28+. The interval must
		// include at least one v3-capable SDK and contain no negative ints.
		if max < 28 || min > max || max > 0x7fffffff {
			return nil, errors.New("invalid v3 signer SDK range")
		}
	}
	sigBytes, _ := signer.take()
	publicKey, _ := signer.take()
	fields := lengthReader{signedData}
	digestBytes, _ := fields.take()
	certBytes, _ := fields.take()
	if scheme == blockV3 {
		_, _ = fields.number()
		_, _ = fields.number()
	}
	attributes, _ := fields.take()
	if err := verifyAttributes(attributes, scheme, present); err != nil {
		return nil, err
	}
	signatures, err := verificationRecords(sigBytes)
	if err != nil {
		return nil, err
	}
	digests, err := verificationRecords(digestBytes)
	if err != nil {
		return nil, err
	}
	if len(signatures) != len(digests) {
		return nil, errors.New("signature and digest algorithm lists differ")
	}
	certs := lengthReader{certBytes}
	der, _ := certs.take()
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(cert.RawSubjectPublicKeyInfo, publicKey) {
		return nil, errors.New("APK signer public key does not match leaf certificate")
	}
	result := make(map[crypto.Hash][]byte)
	for i, signature := range signatures {
		if signature.id != digests[i].id {
			return nil, errors.New("signature and digest algorithm lists differ")
		}
		algorithm, _ := signatureHash(signature.id)
		if len(digests[i].value) != algorithm.Size() {
			return nil, errors.New("invalid APK content digest length")
		}
		h := apkHash(algorithm)
		h.Write(signedData)
		if err := verifySignature(cert.PublicKey, signature.id, algorithm, h.Sum(nil), signature.value); err != nil {
			return nil, fmt.Errorf("algorithm 0x%04x: %w", signature.id, err)
		}
		if previous, found := result[algorithm]; found && !bytes.Equal(previous, digests[i].value) {
			return nil, errors.New("APK signature algorithms disagree on the content digest")
		}
		result[algorithm] = digests[i].value
	}
	return result, nil
}

type verificationRecord struct {
	id    uint32
	value []byte
}

func verificationRecords(data []byte) ([]verificationRecord, error) {
	r := lengthReader{data}
	var result []verificationRecord
	seen := make(map[uint32]bool)
	for len(r.data) != 0 {
		blob, err := r.take()
		if err != nil || len(blob) < 8 || len(result) >= 16 {
			return nil, errors.New("invalid or excessive APK algorithm records")
		}
		id := u32(blob)
		if _, err := signatureHash(id); err != nil {
			return nil, err
		}
		if seen[id] {
			return nil, errors.New("duplicate APK signature algorithm")
		}
		seen[id] = true
		v := lengthReader{blob[4:]}
		value, err := v.take()
		if err != nil || len(value) == 0 || len(v.data) != 0 {
			return nil, errors.New("invalid APK algorithm value")
		}
		result = append(result, verificationRecord{id, value})
	}
	if len(result) == 0 {
		return nil, errors.New("empty APK algorithm list")
	}
	return result, nil
}

func signatureHash(id uint32) (crypto.Hash, error) {
	switch id {
	case 0x0101, 0x0103, 0x0201:
		return crypto.SHA256, nil
	case 0x0102, 0x0104, 0x0202:
		return crypto.SHA512, nil
	default:
		return 0, fmt.Errorf("%w: signature algorithm 0x%04x", ErrUnsupportedSignature, id)
	}
}

func verifySignature(key interface{}, id uint32, h crypto.Hash, digest, signature []byte) error {
	switch id {
	case 0x0101, 0x0102, 0x0103, 0x0104:
		public, ok := key.(*rsa.PublicKey)
		if !ok {
			return errors.New("RSA signature algorithm requires an RSA certificate")
		}
		if public.N.BitLen() < 1024 || public.N.BitLen() > 8192 {
			return fmt.Errorf("%w: RSA key size outside 1024..8192 bits", ErrUnsupportedSignature)
		}
		if id == 0x0101 || id == 0x0102 {
			return rsa.VerifyPSS(public, h, digest, signature, &rsa.PSSOptions{SaltLength: h.Size(), Hash: h})
		}
		return rsa.VerifyPKCS1v15(public, h, digest, signature)
	case 0x0201, 0x0202:
		public, ok := key.(*ecdsa.PublicKey)
		if !ok {
			return errors.New("ECDSA signature algorithm requires an ECDSA certificate")
		}
		if !ecdsa.VerifyASN1(public, digest, signature) {
			return errors.New("ECDSA signature did not verify")
		}
		return nil
	default:
		return fmt.Errorf("%w: signature algorithm 0x%04x", ErrUnsupportedSignature, id)
	}
}

func verifyAttributes(data []byte, scheme uint32, present map[uint32][]byte) error {
	r := lengthReader{data}
	seen := make(map[uint32]bool)
	for len(r.data) != 0 {
		attr, err := r.take()
		if err != nil || len(attr) < 4 {
			return errors.New("invalid APK additional attribute")
		}
		id := u32(attr)
		if seen[id] {
			return errors.New("duplicate APK additional attribute")
		}
		seen[id] = true
		switch id {
		case 0xbeeff00d: // v2 stripping protection: a v3 block must exist.
			if scheme != blockV2 || len(attr) != 8 || u32(attr[4:]) != 3 {
				return fmt.Errorf("%w: stripping-protection attribute", ErrUnsupportedSignature)
			}
			if _, ok := present[blockV3]; !ok {
				return errors.New("APK v3 signature missing despite signed stripping protection")
			}
		case 0x3ba06f8c, 0x559f8b02, 0xc2a6b3ba:
			return fmt.Errorf("%w: key rotation attribute 0x%08x", ErrUnsupportedSignature, id)
		default:
			return fmt.Errorf("%w: additional attribute 0x%08x", ErrUnsupportedSignature, id)
		}
	}
	return nil
}

func apkHash(algorithm crypto.Hash) hash.Hash {
	if algorithm == crypto.SHA512 {
		return sha512.New()
	}
	return sha256.New()
}

// Each of the three protected sections is chunked separately. The signing
// block is omitted; EOCD's central-directory offset is rewritten to its start.
// A chunk digest is H(0xa5 || uint32le(length) || chunk), and the final digest
// is H(0x5a || uint32le(chunkCount) || concatenated chunk digests).
func apkContentDigests(r io.ReaderAt, dir directory, signingOffset int64, algorithms map[crypto.Hash][]byte) (map[crypto.Hash][]byte, error) {
	if signingOffset < 0 || signingOffset > dir.offset || dir.offset > dir.eocdOffset || len(dir.eocd) < 22 {
		return nil, errors.New("invalid APK digest section boundaries")
	}
	eocd := append([]byte(nil), dir.eocd...)
	binary.LittleEndian.PutUint32(eocd[16:], uint32(signingOffset))
	sizes := []int64{signingOffset, dir.eocdOffset - dir.offset, int64(len(eocd))}
	readers := []io.Reader{io.NewSectionReader(r, 0, sizes[0]), io.NewSectionReader(r, dir.offset, sizes[1]), bytes.NewReader(eocd)}
	var count uint64
	for _, n := range sizes {
		count += uint64((n + apkDigestChunk - 1) / apkDigestChunk)
	}
	if count > 0xffffffff {
		return nil, errors.New("too many APK digest chunks")
	}
	var prefix [5]byte
	prefix[0] = 0x5a
	binary.LittleEndian.PutUint32(prefix[1:], uint32(count))
	finals := make(map[crypto.Hash]hash.Hash, len(algorithms))
	chunks := make(map[crypto.Hash]hash.Hash, len(algorithms))
	for algorithm := range algorithms {
		finals[algorithm] = apkHash(algorithm)
		finals[algorithm].Write(prefix[:])
		chunks[algorithm] = apkHash(algorithm)
	}
	buffer := make([]byte, apkDigestChunk)
	prefix[0] = 0xa5
	for i, reader := range readers {
		for remaining := sizes[i]; remaining > 0; {
			n := int64(len(buffer))
			if remaining < n {
				n = remaining
			}
			if _, err := io.ReadFull(reader, buffer[:int(n)]); err != nil {
				return nil, err
			}
			binary.LittleEndian.PutUint32(prefix[1:], uint32(n))
			for algorithm, chunk := range chunks {
				chunk.Reset()
				chunk.Write(prefix[:])
				chunk.Write(buffer[:int(n)])
				finals[algorithm].Write(chunk.Sum(nil))
			}
			remaining -= n
		}
	}
	result := make(map[crypto.Hash][]byte, len(finals))
	for algorithm, h := range finals {
		result[algorithm] = h.Sum(nil)
	}
	return result, nil
}
