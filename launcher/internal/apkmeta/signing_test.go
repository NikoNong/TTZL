package apkmeta

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/binary"
	"math/big"
	"testing"
	"time"
)

func testCertificate(t *testing.T, serial int64) *x509.Certificate {
	t.Helper()
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{byte(serial)}, ed25519.SeedSize))
	template := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "APK parser test"}, NotBefore: time.Unix(0, 0), NotAfter: time.Unix(2000000000, 0), KeyUsage: x509.KeyUsageDigitalSignature}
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

func lp(data []byte) []byte { return append(appendU32(nil, uint32(len(data))), data...) }

func algorithmRecord() []byte {
	return lp(append(appendU32(nil, 0x0103), lp([]byte("structurally present, not a verified signature"))...))
}

func testScheme(cert *x509.Certificate, scheme uint32, padding []byte) []byte {
	signed := lp(algorithmRecord())
	signed = append(signed, lp(lp(cert.Raw))...)
	if scheme == blockV3 || scheme == blockV31 {
		signed = appendU32(signed, 28)
		signed = appendU32(signed, 0x7fffffff)
	}
	signed = append(signed, lp(nil)...)
	signed = append(signed, padding...)
	signer := lp(signed)
	if scheme == blockV3 || scheme == blockV31 {
		signer = appendU32(signer, 28)
		signer = appendU32(signer, 0x7fffffff)
	}
	signer = append(signer, lp(algorithmRecord())...)
	signer = append(signer, lp(cert.RawSubjectPublicKeyInfo)...)
	return lp(lp(signer))
}

func signingPair(id uint32, data []byte) []byte {
	b := make([]byte, 12)
	binary.LittleEndian.PutUint64(b, uint64(len(data)+4))
	binary.LittleEndian.PutUint32(b[8:], id)
	return append(b, data...)
}

func testSigningBlock(pairs ...[]byte) []byte {
	var contents []byte
	for _, pair := range pairs {
		contents = append(contents, pair...)
	}
	b := make([]byte, 8)
	binary.LittleEndian.PutUint64(b, uint64(len(contents)+24))
	b = append(b, contents...)
	b = append(b, b[:8]...)
	return append(b, []byte("APK Sig Block 42")...)
}

func TestV2V3IdentityExtractionIsNotVerification(t *testing.T) {
	cert := testCertificate(t, 1)
	// The signature bytes are deliberately not cryptographic signatures. This
	// test prevents callers from confusing identity extraction with verification.
	for _, scheme := range []uint32{blockV2, blockV3, blockV31} {
		data := testSigningBlock(signingPair(0x12345678, []byte("ignored extension")), signingPair(scheme, testScheme(cert, scheme, nil)))
		signers, schemes, err := readSigningBlock(bytes.NewReader(data), int64(len(data)))
		if err != nil || len(signers) != 1 || signers[0] != certificateFingerprint(cert.Raw) || len(schemes) != 1 {
			t.Fatalf("scheme %x: %v %v %v", scheme, signers, schemes, err)
		}
	}
	for _, pad := range [][]byte{nil, {0, 0, 0, 0}} {
		if _, err := schemeIdentities(testScheme(cert, blockV2, pad), blockV2); err != nil {
			t.Fatalf("v2 zero padding: %v", err)
		}
	}
	if _, err := schemeIdentities(testScheme(cert, blockV2, []byte{1}), blockV2); err == nil {
		t.Fatal("accepted nonzero signed-data tail")
	}
}

func TestSigningBlockRejectsBoundsAndDuplicates(t *testing.T) {
	cert := testCertificate(t, 1)
	pair := signingPair(blockV2, testScheme(cert, blockV2, nil))
	base := testSigningBlock(pair)
	for _, mutate := range []func([]byte){
		func(b []byte) { binary.LittleEndian.PutUint64(b[len(b)-24:], ^uint64(0)) },
		func(b []byte) { binary.LittleEndian.PutUint64(b, 24) },
		func(b []byte) { binary.LittleEndian.PutUint64(b[8:], ^uint64(0)) },
		func(b []byte) { binary.LittleEndian.PutUint64(b[8:], 3) },
		func(b []byte) { binary.LittleEndian.PutUint32(b[20:], 0xffffffff) },
	} {
		data := append([]byte(nil), base...)
		mutate(data)
		if _, _, err := readSigningBlock(bytes.NewReader(data), int64(len(data))); err == nil {
			t.Fatal("accepted invalid signing block")
		}
	}
	duplicate := testSigningBlock(pair, pair)
	if _, _, err := readSigningBlock(bytes.NewReader(duplicate), int64(len(duplicate))); err == nil {
		t.Fatal("accepted duplicate scheme block")
	}
	value := testScheme(cert, blockV3, nil)
	for n := 0; n < len(value); n++ {
		if _, err := schemeIdentities(value[:n], blockV3); err == nil {
			t.Fatalf("accepted truncated signer at byte %d", n)
		}
	}
	broken := append([]byte(nil), value...)
	broken[len(broken)-1] ^= 1
	if _, err := schemeIdentities(broken, blockV3); err == nil {
		t.Fatal("accepted certificate/public-key mismatch")
	}
}

func TestReadSignedAPK(t *testing.T) {
	cert := testCertificate(t, 1)
	base := testZIP(t, []testEntry{{"AndroidManifest.xml", textManifest}})
	dir, err := readDirectory(bytes.NewReader(base), int64(len(base)))
	if err != nil {
		t.Fatal(err)
	}
	block := testSigningBlock(signingPair(blockV2, testScheme(cert, blockV2, nil)))
	data := append(append(append([]byte(nil), base[:dir.offset]...), block...), base[dir.offset:]...)
	binary.LittleEndian.PutUint32(data[len(data)-6:], uint32(dir.offset)+uint32(len(block)))
	info, err := Read(writeTestAPK(t, data))
	if err != nil || len(info.Signers) != 1 || info.Signers[0] != certificateFingerprint(cert.Raw) {
		t.Fatalf("signed APK read: %+v, %v", info, err)
	}
}

func derValue(t *testing.T, value interface{}) []byte {
	t.Helper()
	b, err := asn1.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func derContainer(t *testing.T, class, tag int, parts ...[]byte) []byte {
	t.Helper()
	return derValue(t, asn1.RawValue{Class: class, Tag: tag, IsCompound: true, Bytes: bytes.Join(parts, nil)})
}

func testPKCS7(t *testing.T, cert, extra *x509.Certificate, serial int64) []byte {
	t.Helper()
	version := derValue(t, 1)
	algorithm := derValue(t, pkix.AlgorithmIdentifier{Algorithm: asn1.ObjectIdentifier{1, 3, 101, 112}})
	identifier := derContainer(t, 0, asn1.TagSequence, cert.RawIssuer, derValue(t, big.NewInt(serial)))
	signer := derContainer(t, 0, asn1.TagSequence, version, identifier, algorithm, algorithm, derValue(t, []byte("not a verified signature")))
	dataInfo := derContainer(t, 0, asn1.TagSequence, derValue(t, asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 7, 1}))
	certs := cert.Raw
	if extra != nil {
		certs = append(append([]byte(nil), cert.Raw...), extra.Raw...)
	}
	signed := derContainer(t, 0, asn1.TagSequence, version, derContainer(t, 0, asn1.TagSet, algorithm), dataInfo, derContainer(t, 2, 0, certs), derContainer(t, 0, asn1.TagSet, signer))
	return derContainer(t, 0, asn1.TagSequence, derValue(t, signedDataOID), derContainer(t, 2, 0, signed))
}

func TestV1ExtractsSignerRatherThanWholeChain(t *testing.T) {
	cert, extra := testCertificate(t, 1), testCertificate(t, 2)
	data := testPKCS7(t, cert, extra, 1)
	signers, err := readPKCS7(data)
	if err != nil || len(signers) != 1 || signers[0] != certificateFingerprint(cert.Raw) {
		t.Fatalf("PKCS#7 identities: %v, %v", signers, err)
	}
	if _, err := readPKCS7(testPKCS7(t, cert, extra, 99)); err == nil {
		t.Fatal("accepted signer without matching certificate")
	}
	for n := 0; n < len(data); n++ {
		if _, err := readPKCS7(data[:n]); err == nil {
			t.Fatalf("accepted truncated PKCS#7 at byte %d", n)
		}
	}
	apk := testZIP(t, []testEntry{{"AndroidManifest.xml", textManifest}, {"META-INF/CERT.RSA", string(data)}})
	info, err := Read(writeTestAPK(t, apk))
	if err != nil || len(info.Signers) != 1 || len(info.SigningSchemes) != 1 || info.SigningSchemes[0] != "v1" {
		t.Fatalf("v1 APK: %+v, %v", info, err)
	}
}

func FuzzSigningInputs(f *testing.F) {
	f.Add([]byte{})
	f.Add(testSigningBlock(signingPair(blockV2, []byte{0, 0, 0, 0})))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > maxSchemeSize {
			return
		}
		_, _, _ = readSigningBlock(bytes.NewReader(data), int64(len(data)))
		_, _ = schemeIdentities(data, blockV2)
		_, _ = readPKCS7(data)
	})
}
