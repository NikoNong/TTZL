package apkmeta

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"encoding/asn1"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
)

const (
	maxSigningBlock = 64 << 20
	maxSchemeSize   = 16 << 20
	maxCertificate  = 1 << 20
	blockV2         = uint32(0x7109871a)
	blockV3         = uint32(0xf05368c0)
	blockV31        = uint32(0x1b93ad61)
)

func readSigningBlock(r io.ReaderAt, centralOffset int64) ([]string, []string, error) {
	block, err := loadSigningBlock(r, centralOffset)
	if err != nil {
		return nil, nil, err
	}
	var signers, schemes []string
	for _, id := range []uint32{blockV2, blockV3, blockV31} {
		data, ok := block.schemes[id]
		if !ok {
			continue
		}
		name := map[uint32]string{blockV2: "v2", blockV3: "v3", blockV31: "v3.1"}[id]
		identities, err := schemeIdentities(data, id)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", name, err)
		}
		signers = append(signers, identities...)
		schemes = append(schemes, name)
	}
	return uniqueSorted(signers), uniqueSorted(schemes), nil
}

type signingBlock struct {
	offset  int64
	schemes map[uint32][]byte
}

// loadSigningBlock bounds every read without allocating the entire block.
func loadSigningBlock(r io.ReaderAt, centralOffset int64) (signingBlock, error) {
	result := signingBlock{offset: centralOffset, schemes: make(map[uint32][]byte)}
	if centralOffset < 24 {
		return result, nil
	}
	var footer [24]byte
	if _, err := r.ReadAt(footer[:], centralOffset-24); err != nil {
		return result, err
	}
	if string(footer[8:]) != "APK Sig Block 42" {
		return result, nil
	}
	size := binary.LittleEndian.Uint64(footer[:8])
	if size < 24 || size > maxSigningBlock || size > uint64(centralOffset-8) {
		return result, errors.New("invalid or oversized APK signing block")
	}
	start := centralOffset - int64(size) - 8
	result.offset = start
	var length [8]byte
	if _, err := r.ReadAt(length[:], start); err != nil {
		return result, err
	}
	if binary.LittleEndian.Uint64(length[:]) != size {
		return result, errors.New("APK signing block length headers disagree")
	}
	end := centralOffset - 24
	for offset, count := start+8, 0; offset < end; count++ {
		if count >= 4096 || end-offset < 12 {
			return result, errors.New("truncated or excessive APK signing entries")
		}
		var prefix [12]byte
		if _, err := r.ReadAt(prefix[:], offset); err != nil {
			return result, err
		}
		pairLength := binary.LittleEndian.Uint64(prefix[:8])
		if pairLength < 4 || pairLength > uint64(end-offset-8) {
			return result, errors.New("APK signing entry length is out of bounds")
		}
		id := u32(prefix[8:])
		if id == blockV2 || id == blockV3 || id == blockV31 {
			if _, seen := result.schemes[id]; seen || pairLength-4 > maxSchemeSize {
				return result, errors.New("duplicate or oversized APK signature scheme entry")
			}
			value := make([]byte, int(pairLength-4))
			if _, err := r.ReadAt(value, offset+12); err != nil {
				return result, err
			}
			result.schemes[id] = value
		}
		offset += int64(pairLength) + 8
	}
	return result, nil
}

// lengthReader always checks unsigned lengths before converting to int, making
// the parser safe in 32-bit Windows builds as well as on 64-bit hosts.
type lengthReader struct{ data []byte }

func (r *lengthReader) take() ([]byte, error) {
	if len(r.data) < 4 {
		return nil, errors.New("truncated length-prefixed signing field")
	}
	n := uint64(u32(r.data))
	if n > uint64(len(r.data)-4) {
		return nil, errors.New("signing field length is out of bounds")
	}
	value := r.data[4 : 4+int(n)]
	r.data = r.data[4+int(n):]
	return value, nil
}

func (r *lengthReader) number() (uint32, error) {
	if len(r.data) < 4 {
		return 0, errors.New("truncated signing integer")
	}
	n := u32(r.data)
	r.data = r.data[4:]
	return n, nil
}

func schemeIdentities(data []byte, scheme uint32) ([]string, error) {
	outer := lengthReader{data}
	signers, err := outer.take()
	if err != nil || len(outer.data) != 0 || len(signers) == 0 {
		return nil, errors.New("invalid APK signers sequence")
	}
	sequence := lengthReader{signers}
	var result []string
	for count := 0; len(sequence.data) != 0; count++ {
		if count >= 128 {
			return nil, errors.New("too many APK signers")
		}
		blob, err := sequence.take()
		if err != nil {
			return nil, err
		}
		signer := lengthReader{blob}
		signedData, err := signer.take()
		if err != nil {
			return nil, err
		}
		var min, max uint32
		if scheme == blockV3 || scheme == blockV31 {
			min, err = signer.number()
			if err != nil {
				return nil, err
			}
			max, err = signer.number()
			if err != nil || min > max {
				return nil, errors.New("invalid v3 signer SDK bounds")
			}
		}
		signatures, err := signer.take()
		if err != nil || len(signatures) == 0 {
			return nil, errors.New("missing APK signer signatures")
		}
		if err := checkAlgorithmRecords(signatures); err != nil {
			return nil, fmt.Errorf("signature records: %w", err)
		}
		publicKey, err := signer.take()
		if err != nil || len(publicKey) == 0 || len(signer.data) != 0 {
			return nil, errors.New("invalid APK signer public key field")
		}
		fields := lengthReader{signedData}
		digests, err := fields.take()
		if err != nil || len(digests) == 0 {
			return nil, errors.New("missing APK signer digests")
		}
		if err := checkAlgorithmRecords(digests); err != nil {
			return nil, fmt.Errorf("digest records: %w", err)
		}
		certificates, err := fields.take()
		if err != nil || len(certificates) == 0 {
			return nil, errors.New("missing APK signer certificates")
		}
		if scheme == blockV3 || scheme == blockV31 {
			signedMin, err := fields.number()
			if err != nil {
				return nil, err
			}
			signedMax, err := fields.number()
			if err != nil || signedMin != min || signedMax != max {
				return nil, errors.New("v3 signed and unsigned SDK bounds disagree")
			}
		}
		attributes, err := fields.take()
		if err != nil {
			return nil, errors.New("invalid APK signer additional attributes")
		}
		attributeRecords := lengthReader{attributes}
		for count := 0; len(attributeRecords.data) > 0; count++ {
			record, err := attributeRecords.take()
			if err != nil || len(record) < 4 || count >= 1024 {
				return nil, errors.New("invalid APK signer additional attribute record")
			}
		}
		// Some APK producers append zero padding inside v2 signed-data.
		// Android reads the known fields without requiring this tail to be
		// empty. Permit bounded zero padding, while rejecting arbitrary tails.
		if len(fields.data) > 0 {
			if scheme != blockV2 || len(fields.data) > 4096 {
				return nil, errors.New("unexpected APK signer signed-data tail")
			}
			for _, b := range fields.data {
				if b != 0 {
					return nil, errors.New("nonzero APK signer signed-data tail")
				}
			}
		}
		certs := lengthReader{certificates}
		for i := 0; len(certs.data) != 0; i++ {
			if i >= 128 {
				return nil, errors.New("too many APK signer certificates")
			}
			der, err := certs.take()
			if err != nil || len(der) == 0 || len(der) > maxCertificate {
				return nil, errors.New("invalid APK signer certificate bounds")
			}
			cert, err := x509.ParseCertificate(der)
			if err != nil {
				return nil, fmt.Errorf("invalid DER signer certificate: %w", err)
			}
			if i == 0 {
				// Checking the key field's consistency is structural only. No
				// signature or content digest is verified by Read.
				if !bytes.Equal(cert.RawSubjectPublicKeyInfo, publicKey) {
					return nil, errors.New("APK signer public key does not match leaf certificate")
				}
				result = append(result, certificateFingerprint(der))
			}
		}
	}
	return uniqueSorted(result), nil
}

func checkAlgorithmRecords(data []byte) error {
	records := lengthReader{data}
	for count := 0; len(records.data) > 0; count++ {
		record, err := records.take()
		if err != nil || len(record) < 8 || count >= 128 {
			return errors.New("invalid algorithm record")
		}
		value := lengthReader{record[4:]}
		blob, err := value.take()
		if err != nil || len(blob) == 0 || len(value.data) != 0 {
			return errors.New("invalid algorithm record value")
		}
	}
	return nil
}

func certificateFingerprint(der []byte) string {
	h := sha256.Sum256(der)
	return hex.EncodeToString(h[:])
}

var signedDataOID = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 7, 2}

// readPKCS7 extracts only certificates actually named by SignerInfo, avoiding
// misidentifying intermediate or root certificates as the APK signer.
func readPKCS7(data []byte) ([]string, error) {
	var outer struct {
		Type    asn1.ObjectIdentifier
		Content asn1.RawValue `asn1:"explicit,tag:0"`
	}
	rest, err := asn1.Unmarshal(data, &outer)
	if err != nil || len(rest) != 0 || !outer.Type.Equal(signedDataOID) || outer.Content.Class != 2 || outer.Content.Tag != 0 {
		return nil, errors.New("unsupported v1 container: expected DER PKCS#7 SignedData")
	}
	var signed asn1.RawValue
	rest, err = asn1.Unmarshal(outer.Content.Bytes, &signed)
	if err != nil || len(rest) != 0 || signed.Class != 0 || signed.Tag != asn1.TagSequence {
		return nil, errors.New("invalid v1 SignedData sequence")
	}
	fields, err := asn1Children(signed.Bytes, 7)
	if err != nil || len(fields) < 4 || fields[0].Tag != asn1.TagInteger || fields[1].Tag != asn1.TagSet || fields[2].Tag != asn1.TagSequence {
		return nil, errors.New("invalid v1 SignedData fields")
	}
	index := 3
	if fields[index].Class != 2 || fields[index].Tag != 0 {
		return nil, errors.New("v1 SignedData has no embedded certificates")
	}
	rawCerts, err := asn1Children(fields[index].Bytes, 128)
	if err != nil {
		return nil, err
	}
	certs := make([]*x509.Certificate, 0, len(rawCerts))
	for _, raw := range rawCerts {
		if len(raw.FullBytes) > maxCertificate || raw.Class != 0 || raw.Tag != asn1.TagSequence {
			return nil, errors.New("unsupported or oversized v1 certificate type")
		}
		cert, err := x509.ParseCertificate(raw.FullBytes)
		if err != nil {
			return nil, fmt.Errorf("invalid v1 DER certificate: %w", err)
		}
		certs = append(certs, cert)
	}
	index++
	if index < len(fields) && fields[index].Class == 2 && fields[index].Tag == 1 {
		index++ // Optional CRLs are irrelevant to identity extraction.
	}
	if index != len(fields)-1 || fields[index].Class != 0 || fields[index].Tag != asn1.TagSet {
		return nil, errors.New("invalid v1 signer infos")
	}
	signers, err := asn1Children(fields[index].Bytes, 128)
	if err != nil || len(signers) == 0 {
		return nil, errors.New("v1 SignedData has no signer infos")
	}
	var result []string
	for _, signer := range signers {
		if signer.Class != 0 || signer.Tag != asn1.TagSequence {
			return nil, errors.New("invalid v1 SignerInfo")
		}
		parts, err := asn1Children(signer.Bytes, 9)
		if err != nil || len(parts) < 5 || parts[1].Class != 0 || parts[1].Tag != asn1.TagSequence {
			return nil, errors.New("unsupported v1 signer identifier; issuer and serial number required")
		}
		var identifier struct {
			Issuer asn1.RawValue
			Serial *big.Int
		}
		rest, err := asn1.Unmarshal(parts[1].FullBytes, &identifier)
		if err != nil || len(rest) != 0 || identifier.Serial == nil {
			return nil, errors.New("invalid v1 signer issuer and serial number")
		}
		matched := false
		for _, cert := range certs {
			if cert.SerialNumber.Cmp(identifier.Serial) == 0 && bytes.Equal(cert.RawIssuer, identifier.Issuer.FullBytes) {
				result = append(result, certificateFingerprint(cert.Raw))
				matched = true
			}
		}
		if !matched {
			return nil, errors.New("v1 signer certificate was not found in container")
		}
	}
	return uniqueSorted(result), nil
}

func asn1Children(data []byte, limit int) ([]asn1.RawValue, error) {
	var result []asn1.RawValue
	for len(data) != 0 {
		if len(result) >= limit {
			return nil, errors.New("too many ASN.1 fields")
		}
		var raw asn1.RawValue
		rest, err := asn1.Unmarshal(data, &raw)
		if err != nil || len(rest) >= len(data) {
			return nil, errors.New("invalid ASN.1 field")
		}
		result = append(result, raw)
		data = rest
	}
	return result, nil
}
