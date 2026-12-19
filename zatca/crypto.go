// Package zatca implements Saudi Arabia's FATOORA e-invoicing (ZATCA):
//   - Phase 1: the TLV QR code printed on every tax invoice;
//   - Phase 2: UBL 2.1 XML, invoice hash chain, cryptographic stamp
//     (ECDSA secp256k1 + XAdES), device onboarding (CSR → CSID) and the
//     reporting / clearance APIs.
//
// The package is pure: callers persist keys, counters and documents.
package zatca

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/asn1"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
)

var (
	oidECPublicKey     = asn1.ObjectIdentifier{1, 2, 840, 10045, 2, 1}
	oidSecp256k1       = asn1.ObjectIdentifier{1, 3, 132, 0, 10}
	oidECDSAWithSHA256 = asn1.ObjectIdentifier{1, 2, 840, 10045, 4, 3, 2}
)

// PrivateKey is a ZATCA signing key (secp256k1).
type PrivateKey struct{ k *secp256k1.PrivateKey }

// GenerateKey creates a new secp256k1 key.
func GenerateKey() (*PrivateKey, error) {
	k, err := secp256k1.GeneratePrivateKeyFromRand(rand.Reader)
	if err != nil {
		return nil, err
	}
	return &PrivateKey{k: k}, nil
}

type sec1Key struct {
	Version    int
	PrivateKey []byte
	Params     asn1.ObjectIdentifier `asn1:"optional,explicit,tag:0"`
	PublicKey  asn1.BitString        `asn1:"optional,explicit,tag:1"`
}

// PEM encodes the key as an SEC1 "EC PRIVATE KEY" block.
func (p *PrivateKey) PEM() string {
	pub := p.k.PubKey().SerializeUncompressed()
	der, _ := asn1.Marshal(sec1Key{
		Version: 1, PrivateKey: p.k.Serialize(), Params: oidSecp256k1,
		PublicKey: asn1.BitString{Bytes: pub, BitLength: len(pub) * 8},
	})
	return string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}))
}

// ParsePrivateKey reads a PEM (SEC1) or bare base64 secp256k1 key.
func ParsePrivateKey(s string) (*PrivateKey, error) {
	var der []byte
	if b, _ := pem.Decode([]byte(s)); b != nil {
		der = b.Bytes
	} else {
		d, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
		if err != nil {
			return nil, errors.New("zatca: private key is not PEM or base64")
		}
		der = d
	}
	var k sec1Key
	if _, err := asn1.Unmarshal(der, &k); err != nil {
		return nil, fmt.Errorf("zatca: parse private key: %w", err)
	}
	if len(k.Params) > 0 && !k.Params.Equal(oidSecp256k1) {
		return nil, errors.New("zatca: private key must be secp256k1")
	}
	return &PrivateKey{k: secp256k1.PrivKeyFromBytes(k.PrivateKey)}, nil
}

// PublicKeyDER is the SubjectPublicKeyInfo of the key.
func (p *PrivateKey) PublicKeyDER() []byte {
	pub := p.k.PubKey().SerializeUncompressed()
	der, _ := asn1.Marshal(struct {
		Alg struct {
			Algorithm  asn1.ObjectIdentifier
			Parameters asn1.ObjectIdentifier
		}
		Key asn1.BitString
	}{
		Alg: struct {
			Algorithm  asn1.ObjectIdentifier
			Parameters asn1.ObjectIdentifier
		}{oidECPublicKey, oidSecp256k1},
		Key: asn1.BitString{Bytes: pub, BitLength: len(pub) * 8},
	})
	return der
}

// SignSHA256 returns the DER ECDSA signature of SHA-256(data).
func (p *PrivateKey) SignSHA256(data []byte) []byte {
	sum := sha256.Sum256(data)
	return ecdsa.Sign(p.k, sum[:]).Serialize()
}

// VerifySHA256 checks a DER ECDSA signature of SHA-256(data) against a
// SubjectPublicKeyInfo.
func VerifySHA256(spki, data, sig []byte) bool {
	var info struct {
		Alg asn1.RawValue
		Key asn1.BitString
	}
	if _, err := asn1.Unmarshal(spki, &info); err != nil {
		return false
	}
	pub, err := secp256k1.ParsePubKey(info.Key.Bytes)
	if err != nil {
		return false
	}
	s, err := ecdsa.ParseDERSignature(sig)
	if err != nil {
		return false
	}
	sum := sha256.Sum256(data)
	return s.Verify(sum[:], pub)
}

// ---------------------------------------------------------------------------
// CSR
// ---------------------------------------------------------------------------

// Environment selects the ZATCA gateway and certificate template.
type Environment string

const (
	EnvDeveloper  Environment = "developer"  // developer portal (free-form, OTP 123345)
	EnvSimulation Environment = "simulation" // pre-production with real taxpayer OTPs
	EnvProduction Environment = "production"
)

// templateName is the certificateTemplateName ZATCA expects per environment.
func (e Environment) templateName() string {
	switch e {
	case EnvProduction:
		return "ZATCA-Code-Signing"
	case EnvSimulation:
		return "PREZATCA-Code-Signing"
	default:
		return "TSTZATCA-Code-Signing"
	}
}

// CSRInput is the EGS unit's identity, as required by the ZATCA onboarding
// specification.
type CSRInput struct {
	CommonName       string // EGS unit name, e.g. "TruERP-POS-1"
	SerialNumber     string // "1-TruERP|2-1.0|3-<uuid>"
	OrganizationUnit string // branch name (or 10-digit TIN for VAT groups)
	OrganizationName string // taxpayer name
	CountryCode      string // "SA"
	VATNumber        string // 15 digits
	InvoiceTypes     string // "1100" = standard + simplified
	Location         string // branch address
	Industry         string // business category
	Environment      Environment
}

func (in CSRInput) validate() error {
	switch {
	case strings.TrimSpace(in.CommonName) == "":
		return errors.New("common name is required")
	case strings.TrimSpace(in.SerialNumber) == "":
		return errors.New("EGS serial number is required")
	case strings.TrimSpace(in.OrganizationName) == "":
		return errors.New("organization name is required")
	case len(in.VATNumber) != 15:
		return errors.New("VAT number must be 15 digits")
	case len(in.InvoiceTypes) != 4:
		return errors.New("invoice types must be 4 digits, e.g. 1100")
	}
	return nil
}

func attr(oid asn1.ObjectIdentifier, value string) asn1.RawValue {
	v, _ := asn1.MarshalWithParams(value, "utf8")
	seq, _ := asn1.Marshal(struct {
		Type  asn1.ObjectIdentifier
		Value asn1.RawValue
	}{oid, asn1.RawValue{FullBytes: v}})
	set, _ := asn1.Marshal(asn1.RawValue{Class: asn1.ClassUniversal, Tag: asn1.TagSet, IsCompound: true, Bytes: seq})
	return asn1.RawValue{FullBytes: set}
}

func rdnSequence(rdns ...asn1.RawValue) []byte {
	var body []byte
	for _, r := range rdns {
		body = append(body, r.FullBytes...)
	}
	out, _ := asn1.Marshal(asn1.RawValue{Class: asn1.ClassUniversal, Tag: asn1.TagSequence, IsCompound: true, Bytes: body})
	return out
}

// CreateCSR builds and signs a ZATCA-compliant PKCS#10 request, returning
// its PEM text.
func CreateCSR(key *PrivateKey, in CSRInput) (string, error) {
	if err := in.validate(); err != nil {
		return "", fmt.Errorf("zatca csr: %w", err)
	}
	if in.CountryCode == "" {
		in.CountryCode = "SA"
	}
	country, _ := asn1.MarshalWithParams(in.CountryCode, "printable")
	countryAttr, _ := asn1.Marshal(struct {
		Type  asn1.ObjectIdentifier
		Value asn1.RawValue
	}{asn1.ObjectIdentifier{2, 5, 4, 6}, asn1.RawValue{FullBytes: country}})
	countrySet, _ := asn1.Marshal(asn1.RawValue{Class: asn1.ClassUniversal, Tag: asn1.TagSet, IsCompound: true, Bytes: countryAttr})
	subject := rdnSequence(
		asn1.RawValue{FullBytes: countrySet},
		attr(asn1.ObjectIdentifier{2, 5, 4, 11}, in.OrganizationUnit),
		attr(asn1.ObjectIdentifier{2, 5, 4, 10}, in.OrganizationName),
		attr(asn1.ObjectIdentifier{2, 5, 4, 3}, in.CommonName),
	)

	// subjectAltName: directoryName with the EGS details.
	dir := rdnSequence(
		attr(asn1.ObjectIdentifier{2, 5, 4, 4}, in.SerialNumber),                        // SN
		attr(asn1.ObjectIdentifier{0, 9, 2342, 19200300, 100, 1, 1}, in.VATNumber),      // UID
		attr(asn1.ObjectIdentifier{2, 5, 4, 12}, in.InvoiceTypes),                       // title
		attr(asn1.ObjectIdentifier{2, 5, 4, 26}, nonEmpty(in.Location, "Saudi Arabia")), // registeredAddress
		attr(asn1.ObjectIdentifier{2, 5, 4, 15}, nonEmpty(in.Industry, "Retail")),       // businessCategory
	)
	dirName, _ := asn1.Marshal(asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 4, IsCompound: true, Bytes: dir})
	generalNames, _ := asn1.Marshal(asn1.RawValue{Class: asn1.ClassUniversal, Tag: asn1.TagSequence, IsCompound: true, Bytes: dirName})

	template, _ := asn1.MarshalWithParams(in.Environment.templateName(), "printable")
	type extension struct {
		ID    asn1.ObjectIdentifier
		Value []byte
	}
	exts, _ := asn1.Marshal([]extension{
		{asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 311, 20, 2}, template},
		{asn1.ObjectIdentifier{2, 5, 29, 17}, generalNames},
	})
	extSet, _ := asn1.Marshal(asn1.RawValue{Class: asn1.ClassUniversal, Tag: asn1.TagSet, IsCompound: true, Bytes: exts})
	extReq, _ := asn1.Marshal(struct {
		Type   asn1.ObjectIdentifier
		Values asn1.RawValue
	}{asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 14}, asn1.RawValue{FullBytes: extSet}})
	attrs, _ := asn1.Marshal(asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 0, IsCompound: true, Bytes: extReq})

	version, _ := asn1.Marshal(0)
	var infoBody []byte
	infoBody = append(infoBody, version...)
	infoBody = append(infoBody, subject...)
	infoBody = append(infoBody, key.PublicKeyDER()...)
	infoBody = append(infoBody, attrs...)
	info, _ := asn1.Marshal(asn1.RawValue{Class: asn1.ClassUniversal, Tag: asn1.TagSequence, IsCompound: true, Bytes: infoBody})

	sig := key.SignSHA256(info)
	algID, _ := asn1.Marshal(struct{ Algorithm asn1.ObjectIdentifier }{oidECDSAWithSHA256})
	sigBits, _ := asn1.Marshal(asn1.BitString{Bytes: sig, BitLength: len(sig) * 8})
	var csrBody []byte
	csrBody = append(csrBody, info...)
	csrBody = append(csrBody, algID...)
	csrBody = append(csrBody, sigBits...)
	csr, _ := asn1.Marshal(asn1.RawValue{Class: asn1.ClassUniversal, Tag: asn1.TagSequence, IsCompound: true, Bytes: csrBody})
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csr})), nil
}

func nonEmpty(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}

// ---------------------------------------------------------------------------
// Certificate (CSID)
// ---------------------------------------------------------------------------

// Certificate is the part of a ZATCA CSID that the cryptographic stamp needs.
// It is parsed by hand: Go's crypto/x509 rejects secp256k1 keys.
type Certificate struct {
	Base64       string // DER, base64 — the X509Certificate element value
	IssuerName   string // "CN=…, DC=…" (most specific first)
	SerialNumber string // decimal
	PublicKey    []byte // SubjectPublicKeyInfo DER (QR tag 8)
	Signature    []byte // certificate signature value (QR tag 9)
}

// ParseBinarySecurityToken decodes the token returned by the CSID APIs
// (base64 of the certificate's base64 text).
func ParseBinarySecurityToken(token string) (*Certificate, error) {
	inner, err := base64.StdEncoding.DecodeString(strings.TrimSpace(token))
	if err != nil {
		return nil, fmt.Errorf("zatca: token is not base64: %w", err)
	}
	return ParseCertificate(string(inner))
}

// ParseCertificate reads a base64 (or PEM) DER certificate.
func ParseCertificate(s string) (*Certificate, error) {
	s = strings.TrimSpace(s)
	if b, _ := pem.Decode([]byte(s)); b != nil {
		s = base64.StdEncoding.EncodeToString(b.Bytes)
	}
	s = strings.Join(strings.Fields(s), "")
	der, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("zatca: certificate is not base64: %w", err)
	}
	var cert struct {
		TBS asn1.RawValue
		Alg asn1.RawValue
		Sig asn1.BitString
	}
	if _, err := asn1.Unmarshal(der, &cert); err != nil {
		return nil, fmt.Errorf("zatca: parse certificate: %w", err)
	}
	var tbs struct {
		Version   int `asn1:"optional,explicit,default:0,tag:0"`
		Serial    *big.Int
		Alg       asn1.RawValue
		Issuer    asn1.RawValue
		Validity  asn1.RawValue
		Subject   asn1.RawValue
		PublicKey asn1.RawValue
	}
	if _, err := asn1.Unmarshal(cert.TBS.FullBytes, &tbs); err != nil {
		return nil, fmt.Errorf("zatca: parse certificate body: %w", err)
	}
	issuer, err := formatName(tbs.Issuer.FullBytes)
	if err != nil {
		return nil, err
	}
	return &Certificate{
		Base64:       s,
		IssuerName:   issuer,
		SerialNumber: tbs.Serial.String(),
		PublicKey:    tbs.PublicKey.FullBytes,
		Signature:    cert.Sig.Bytes,
	}, nil
}

var attrShortNames = map[string]string{
	"2.5.4.3": "CN", "2.5.4.6": "C", "2.5.4.7": "L", "2.5.4.8": "ST", "2.5.4.10": "O", "2.5.4.11": "OU",
	"0.9.2342.19200300.100.1.25": "DC", "1.2.840.113549.1.9.1": "E",
}

// formatName renders an X.501 Name most-specific first: "CN=x, DC=y, DC=z".
func formatName(der []byte) (string, error) {
	var rdns []asn1.RawValue
	if _, err := asn1.Unmarshal(der, &rdns); err != nil {
		return "", fmt.Errorf("zatca: parse name: %w", err)
	}
	parts := make([]string, 0, len(rdns))
	for i := len(rdns) - 1; i >= 0; i-- {
		var atvs []struct {
			Type  asn1.ObjectIdentifier
			Value asn1.RawValue
		}
		if _, err := asn1.UnmarshalWithParams(rdns[i].FullBytes, &atvs, "set"); err != nil {
			return "", fmt.Errorf("zatca: parse name attribute: %w", err)
		}
		for _, a := range atvs {
			name := attrShortNames[a.Type.String()]
			if name == "" {
				name = a.Type.String()
			}
			parts = append(parts, name+"="+string(a.Value.Bytes))
		}
	}
	return strings.Join(parts, ", "), nil
}
