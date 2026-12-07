package apkmeta

import (
	"archive/zip"
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// These are synthetic signed parser fixtures, never a game or trusted release.
type verificationFixture struct {
	scheme         uint32
	key            crypto.Signer
	certificate    *x509.Certificate
	algorithms     []uint32
	digestIDs      []uint32
	attributes     []byte
	publicKey      []byte
	badSignature   bool
	badDigest      bool
	minSDK         uint32
	maxSDK         uint32
	unsignedMinSDK uint32
	pssSalt        int
}

func verificationCertificate(t *testing.T, key crypto.Signer) *x509.Certificate {
	t.Helper()
	// Expired/self-signed is intentional: Android app certificates are not TLS
	// certificates and verification must not substitute a Web PKI trust check.
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Synthetic APK verification fixture"}, NotBefore: time.Unix(0, 0), NotAfter: time.Unix(1, 0), KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

func verificationRSA(t *testing.T) verificationFixture {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return verificationFixture{scheme: blockV2, key: key, certificate: verificationCertificate(t, key), algorithms: []uint32{0x0103}}
}

func verificationEC(t *testing.T) verificationFixture {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return verificationFixture{scheme: blockV2, key: key, certificate: verificationCertificate(t, key), algorithms: []uint32{0x0201}}
}

func verificationBase(t *testing.T, payload int) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	if err := w.SetComment("authenticated ZIP comment"); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []testEntry{{"AndroidManifest.xml", textManifest}, {"assets/test-only.bin", strings.Repeat("x", payload)}} {
		f, err := w.CreateHeader(&zip.FileHeader{Name: entry.name, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(entry.contents)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// Deliberately independent, in-memory implementation for small test inputs;
// production streams each section and both hash algorithms in one pass.
func referenceContentDigest(algorithm crypto.Hash, sections ...[]byte) []byte {
	var chunkDigests []byte
	count := uint32(0)
	for _, section := range sections {
		for len(section) != 0 {
			n := len(section)
			if n > 1048576 {
				n = 1048576
			}
			message := appendU32([]byte{0xa5}, uint32(n))
			message = append(message, section[:n]...)
			h := algorithm.New()
			h.Write(message)
			chunkDigests = append(chunkDigests, h.Sum(nil)...)
			count++
			section = section[n:]
		}
	}
	h := algorithm.New()
	h.Write(append(appendU32([]byte{0x5a}, count), chunkDigests...))
	return h.Sum(nil)
}

func fixtureAlgorithmHash(id uint32) crypto.Hash {
	if id == 0x0102 || id == 0x0104 || id == 0x0202 {
		return crypto.SHA512
	}
	return crypto.SHA256
}

func signedFixtureScheme(t *testing.T, base []byte, cfg verificationFixture) []byte {
	t.Helper()
	dir, err := readDirectory(bytes.NewReader(base), int64(len(base)))
	if err != nil {
		t.Fatal(err)
	}
	digestIDs := cfg.digestIDs
	if digestIDs == nil {
		digestIDs = cfg.algorithms
	}
	var digests []byte
	for _, id := range digestIDs {
		digest := referenceContentDigest(fixtureAlgorithmHash(id), base[:dir.offset], base[dir.offset:dir.eocdOffset], dir.eocd)
		if cfg.badDigest {
			digest[0] ^= 1
		}
		digests = append(digests, lp(append(appendU32(nil, id), lp(digest)...))...)
	}
	signed := append(lp(digests), lp(lp(cfg.certificate.Raw))...)
	min, max := cfg.minSDK, cfg.maxSDK
	if min == 0 {
		min = 28
	}
	if max == 0 {
		max = 0x7fffffff
	}
	if cfg.scheme == blockV3 || cfg.scheme == blockV31 {
		signed = appendU32(signed, min)
		signed = appendU32(signed, max)
	}
	signed = append(signed, lp(cfg.attributes)...)
	if cfg.scheme == blockV2 {
		signed = append(signed, 0, 0, 0, 0) // Observed producer padding.
	}
	var signatures []byte
	for _, id := range cfg.algorithms {
		h := fixtureAlgorithmHash(id)
		digest := h.New()
		digest.Write(signed)
		var options crypto.SignerOpts = h
		if id == 0x0101 || id == 0x0102 {
			salt := h.Size()
			if cfg.pssSalt != 0 {
				salt = cfg.pssSalt
			}
			options = &rsa.PSSOptions{SaltLength: salt, Hash: h}
		}
		sig, err := cfg.key.Sign(rand.Reader, digest.Sum(nil), options)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.badSignature {
			sig[len(sig)/2] ^= 1
		}
		signatures = append(signatures, lp(append(appendU32(nil, id), lp(sig)...))...)
	}
	signer := lp(signed)
	if cfg.scheme == blockV3 || cfg.scheme == blockV31 {
		if cfg.unsignedMinSDK != 0 {
			min = cfg.unsignedMinSDK
		}
		signer = appendU32(signer, min)
		signer = appendU32(signer, max)
	}
	signer = append(signer, lp(signatures)...)
	publicKey := cfg.publicKey
	if publicKey == nil {
		publicKey = cfg.certificate.RawSubjectPublicKeyInfo
	}
	signer = append(signer, lp(publicKey)...)
	return lp(lp(signer))
}

func insertFixtureBlock(t *testing.T, base []byte, pairs ...[]byte) []byte {
	t.Helper()
	dir, err := readDirectory(bytes.NewReader(base), int64(len(base)))
	if err != nil {
		t.Fatal(err)
	}
	block := testSigningBlock(pairs...)
	data := append(append(append([]byte(nil), base[:dir.offset]...), block...), base[dir.offset:]...)
	binary.LittleEndian.PutUint32(data[dir.eocdOffset+int64(len(block))+16:], uint32(dir.offset)+uint32(len(block)))
	return data
}

func signedFixtureAPK(t *testing.T, base []byte, configs ...verificationFixture) []byte {
	t.Helper()
	var pairs [][]byte
	for _, cfg := range configs {
		pairs = append(pairs, signingPair(cfg.scheme, signedFixtureScheme(t, base, cfg)))
	}
	return insertFixtureBlock(t, base, pairs...)
}

func TestVerifyAllSupportedAlgorithms(t *testing.T) {
	base := verificationBase(t, 2*apkDigestChunk+37)
	rsaFixture, ecFixture := verificationRSA(t), verificationEC(t)
	for _, scheme := range []uint32{blockV2, blockV3} {
		for _, id := range []uint32{0x0101, 0x0102, 0x0103, 0x0104, 0x0201, 0x0202} {
			t.Run(fmt.Sprintf("%x/%x", scheme, id), func(t *testing.T) {
				cfg := rsaFixture
				if id >= 0x0200 {
					cfg = ecFixture
				}
				cfg.scheme, cfg.algorithms = scheme, []uint32{id}
				data := signedFixtureAPK(t, base, cfg)
				if err := Verify(writeTestAPK(t, data)); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
	rsaFixture.algorithms = []uint32{0x0101, 0x0102, 0x0103, 0x0104}
	data := signedFixtureAPK(t, base, rsaFixture)
	if err := verifyAPK(bytes.NewReader(data), int64(len(data))); err != nil {
		t.Fatalf("multiple signature algorithms: %v", err)
	}
	rsaFixture.scheme, rsaFixture.minSDK = blockV3, 24
	data = signedFixtureAPK(t, base, rsaFixture)
	if err := verifyAPK(bytes.NewReader(data), int64(len(data))); err != nil {
		t.Fatalf("valid producer v3 range starts at app minSdk below 28: %v", err)
	}
}

func TestVerifyRejectsAuthenticButInconsistentOrUnsupportedSigners(t *testing.T) {
	base := verificationBase(t, 9)
	good, other := verificationRSA(t), verificationRSA(t)
	for _, tc := range []struct {
		name        string
		mutate      func(*verificationFixture)
		want        string
		unsupported bool
	}{
		{"bad signature", func(c *verificationFixture) { c.badSignature = true }, "verification error", false},
		{"bad content digest", func(c *verificationFixture) { c.badDigest = true }, "content digest mismatch", false},
		{"wrong certificate", func(c *verificationFixture) { c.certificate = other.certificate }, "verification error", false},
		{"wrong public key", func(c *verificationFixture) { c.publicKey = other.certificate.RawSubjectPublicKeyInfo }, "public key", false},
		{"algorithm mismatch", func(c *verificationFixture) { c.digestIDs = []uint32{0x0101} }, "algorithm lists differ", false},
		{"algorithm duplicate", func(c *verificationFixture) { c.algorithms = []uint32{0x0103, 0x0103} }, "duplicate", false},
		{"unknown algorithm", func(c *verificationFixture) { c.algorithms = []uint32{0x7777} }, "algorithm 0x7777", true},
		{"verity", func(c *verificationFixture) { c.algorithms = []uint32{0x0421} }, "algorithm 0x0421", true},
		{"PSS wrong salt length", func(c *verificationFixture) { c.algorithms, c.pssSalt = []uint32{0x0101}, 20 }, "verification error", false},
		{"signed SDK differs", func(c *verificationFixture) { c.scheme, c.unsignedMinSDK = blockV3, 29 }, "SDK bounds disagree", false},
		{"SDK inverted", func(c *verificationFixture) { c.scheme, c.minSDK, c.maxSDK = blockV3, 35, 28 }, "SDK bounds", false},
		{"SDK negative int32", func(c *verificationFixture) { c.scheme, c.maxSDK = blockV3, 0xffffffff }, "SDK range", false},
		{"SDK outside v3", func(c *verificationFixture) { c.scheme, c.minSDK, c.maxSDK = blockV3, 24, 27 }, "SDK range", false},
		{"rotation", func(c *verificationFixture) { c.scheme, c.attributes = blockV3, lp(appendU32(nil, 0x3ba06f8c)) }, "key rotation", true},
		{"stripped v3.1", func(c *verificationFixture) { c.scheme, c.attributes = blockV3, lp(appendU32(nil, 0x559f8b02)) }, "key rotation", true},
		{"stripped v3", func(c *verificationFixture) { c.attributes = lp(appendU32(appendU32(nil, 0xbeeff00d), 3)) }, "stripping protection", false},
		{"unknown attribute", func(c *verificationFixture) { c.attributes = lp(appendU32(nil, 0x77777777)) }, "additional attribute", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := good
			tc.mutate(&cfg)
			data := signedFixtureAPK(t, base, cfg)
			err := verifyAPK(bytes.NewReader(data), int64(len(data)))
			if err == nil || !strings.Contains(err.Error(), tc.want) || errors.Is(err, ErrUnsupportedSignature) != tc.unsupported {
				t.Fatalf("got %v; want %q, unsupported=%v", err, tc.want, tc.unsupported)
			}
		})
	}
}

func TestVerifyProtectsAllThreeAPKSections(t *testing.T) {
	base := verificationBase(t, apkDigestChunk+11)
	data := signedFixtureAPK(t, base, verificationRSA(t))
	dir, err := readDirectory(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	for _, offset := range []int64{100, apkDigestChunk + 2, dir.offset + 46, int64(len(data) - 1)} {
		t.Run(fmt.Sprint(offset), func(t *testing.T) {
			changed := append([]byte(nil), data...)
			changed[offset] ^= 1
			if err := verifyAPK(bytes.NewReader(changed), int64(len(changed))); err == nil || !strings.Contains(err.Error(), "content digest mismatch") {
				t.Fatalf("tampering at %d: %v", offset, err)
			}
		})
	}
}

func TestVerifyV3CannotFallBackToV2(t *testing.T) {
	base, v2 := verificationBase(t, 19), verificationRSA(t)
	v3 := v2
	v3.scheme = blockV3
	badV2, badV3 := v2, v3
	badV2.badSignature, badV3.badSignature = true, true
	for _, tc := range []struct {
		name string
		v2   verificationFixture
		v3   verificationFixture
		pass bool
	}{
		{"both valid", v2, v3, true},
		{"v3 invalid with valid v2", v2, badV3, false},
		{"v3 valid with invalid v2", badV2, v3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := signedFixtureAPK(t, base, tc.v2, tc.v3)
			if err := verifyAPK(bytes.NewReader(data), int64(len(data))); (err == nil) != tc.pass {
				t.Fatalf("pass=%v: %v", tc.pass, err)
			}
		})
	}
	v2Pair := signingPair(blockV2, signedFixtureScheme(t, base, v2))
	for _, pair := range [][]byte{signingPair(blockV3, []byte{0, 0, 0, 0}), signingPair(blockV31, nil)} {
		data := insertFixtureBlock(t, base, v2Pair, pair)
		if err := verifyAPK(bytes.NewReader(data), int64(len(data))); err == nil {
			t.Fatal("fell back to valid v2 after invalid/unsupported newer scheme")
		}
	}
}

func TestVerifyMultipleSigners(t *testing.T) {
	base := verificationBase(t, 9)
	first, second := verificationRSA(t), verificationEC(t)
	for _, scheme := range []uint32{blockV2, blockV3} {
		for _, badSecond := range []bool{false, true} {
			first.scheme, second.scheme, second.badSignature = scheme, scheme, badSecond
			a, b := signedFixtureScheme(t, base, first), signedFixtureScheme(t, base, second)
			combined := lp(append(append([]byte(nil), a[4:]...), b[4:]...))
			data := insertFixtureBlock(t, base, signingPair(scheme, combined))
			err := verifyAPK(bytes.NewReader(data), int64(len(data)))
			if (err == nil) != (scheme == blockV2 && !badSecond) {
				t.Fatalf("scheme=%x badSecond=%v: %v", scheme, badSecond, err)
			}
		}
	}
}

func TestVerifySignersExcludesInjectedUnauthenticatedWeakerScheme(t *testing.T) {
	base := verificationBase(t, 19)
	trustedCert := testCertificate(t, 1)
	attacker := verificationEC(t)
	attacker.scheme = blockV3
	// The signing block itself is not content-hashed. An attacker can copy a
	// trusted certificate into a structurally valid but fake v2 signer while
	// signing different APK contents with their own real v3 key.
	data := insertFixtureBlock(t, base,
		signingPair(blockV2, testScheme(trustedCert, blockV2, nil)),
		signingPair(blockV3, signedFixtureScheme(t, base, attacker)),
	)
	path := writeTestAPK(t, data)
	metadata, err := Read(path)
	if err != nil || len(metadata.Signers) != 2 {
		t.Fatalf("metadata should report both unverified identities: %+v %v", metadata, err)
	}
	verified, err := VerifySigners(path)
	if err != nil || len(verified) != 1 || verified[0] != certificateFingerprint(attacker.certificate.Raw) {
		t.Fatalf("authenticated signer: %v %v", verified, err)
	}
	if verified[0] == certificateFingerprint(trustedCert.Raw) {
		t.Fatal("injected trusted certificate bypassed signer authentication")
	}
}

func TestVerifyRejectsUnsignedV1AndMetadataOnlyFixture(t *testing.T) {
	cert := testCertificate(t, 1)
	for _, base := range [][]byte{
		verificationBase(t, 1),
		testZIP(t, []testEntry{{"AndroidManifest.xml", textManifest}, {"META-INF/CERT.RSA", string(testPKCS7(t, cert, nil, 1))}}),
	} {
		if err := verifyAPK(bytes.NewReader(base), int64(len(base))); !errors.Is(err, ErrUnsupportedSignature) {
			t.Fatalf("unsigned/v1 accepted: %v", err)
		}
	}
	base := verificationBase(t, 1)
	data := insertFixtureBlock(t, base, signingPair(blockV2, testScheme(cert, blockV2, nil)))
	if _, err := Read(writeTestAPK(t, data)); err != nil {
		t.Fatalf("identity-only fixture should still parse: %v", err)
	}
	if err := verifyAPK(bytes.NewReader(data), int64(len(data))); err == nil {
		t.Fatal("identity extraction mistaken for cryptographic verification")
	}
}

func TestContentDigestResetsChunkBoundariesForEachSection(t *testing.T) {
	prefix := bytes.Repeat([]byte{0x41}, apkDigestChunk+1)
	central := bytes.Repeat([]byte{0x42}, apkDigestChunk+17)
	eocd := append(make([]byte, 22), bytes.Repeat([]byte{0x43}, 65535)...)
	binary.LittleEndian.PutUint32(eocd, 0x06054b50)
	binary.LittleEndian.PutUint16(eocd[20:], 65535)
	signing := bytes.Repeat([]byte{0x44}, 4096)
	offset := len(prefix) + len(signing)
	binary.LittleEndian.PutUint32(eocd[16:], uint32(offset))
	data := bytes.Join([][]byte{prefix, signing, central, eocd}, nil)
	dir := directory{offset: int64(offset), eocdOffset: int64(offset + len(central)), eocd: eocd}
	actual, err := apkContentDigests(bytes.NewReader(data), dir, int64(len(prefix)), map[crypto.Hash][]byte{crypto.SHA256: nil, crypto.SHA512: nil})
	if err != nil {
		t.Fatal(err)
	}
	corrected := append([]byte(nil), eocd...)
	binary.LittleEndian.PutUint32(corrected[16:], uint32(len(prefix)))
	for _, algorithm := range []crypto.Hash{crypto.SHA256, crypto.SHA512} {
		want := referenceContentDigest(algorithm, prefix, central, corrected)
		if !bytes.Equal(actual[algorithm], want) {
			t.Fatalf("%s: got %s, want %s", algorithm, hex.EncodeToString(actual[algorithm]), hex.EncodeToString(want))
		}
	}
}

// Optional integration uses existing large files in place: no APK copies.
func TestVerifyRealAPKFixtures(t *testing.T) {
	paths := os.Getenv("APKMETA_VERIFY_FIXTURES")
	if paths == "" {
		t.Skip("set APKMETA_VERIFY_FIXTURES for real APK cryptographic verification")
	}
	for _, path := range filepath.SplitList(paths) {
		t.Run(filepath.Base(path), func(t *testing.T) {
			start := time.Now()
			signers, err := VerifySigners(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("verified APK signature and full content digest: %s; authenticated signers=%v (%s)", path, signers, time.Since(start))
		})
	}
}

func FuzzVerifyMalformedAPK(f *testing.F) {
	f.Add([]byte{})
	f.Add(testSigningBlock(signingPair(blockV3, []byte{0, 0, 0, 0})))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 2<<20 {
			return
		}
		_ = verifyAPK(bytes.NewReader(data), int64(len(data)))
		_, _ = verifyScheme(data, blockV3, nil)
		_, _ = verificationRecords(data)
	})
}
