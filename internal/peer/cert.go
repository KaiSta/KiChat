package peer

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// certFile is the listener's key pair, beside the encrypted database. It is this
// app's own generated key rather than a credential the user holds, which is why
// it is a file in the data directory and not an entry in the secret store: the
// guest pins its fingerprint during pairing, so losing or rotating it costs a
// re-pair and nothing else.
const certFile = "peer-tls.pem"

// EnsureCert returns the listener's certificate, creating it on first use.
//
// A file that exists but cannot be parsed is replaced rather than reported: it
// is our own generated key, and a corrupt one would otherwise strand the sharing
// switch with no way out in the window. A guest that had pinned the old one has
// to pair again, which is the same consequence as rotating it deliberately.
func EnsureCert(dir string) (tls.Certificate, string, error) {
	path := filepath.Join(dir, certFile)
	if raw, err := os.ReadFile(path); err == nil {
		if cert, err := tls.X509KeyPair(raw, raw); err == nil {
			fingerprint, err := Fingerprint(cert.Certificate)
			if err != nil {
				return tls.Certificate{}, "", err
			}
			return cert, fingerprint, nil
		}
	}
	cert, raw, err := generateCert()
	if err != nil {
		return tls.Certificate{}, "", err
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		return tls.Certificate{}, "", fmt.Errorf("peer certificate: %w", err)
	}
	fingerprint, err := Fingerprint(cert.Certificate)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	return cert, fingerprint, nil
}

// generateCert makes the self-signed leaf the listener presents.
//
// The subject names are deliberately fixed rather than derived from the
// hostname: a pinned key is identified by its fingerprint, never by a name, and
// a certificate whose DNS name changed with the machine's hostname would look
// like a different peer for no gain. Ten years because rotation is a manual act
// here, and an expiry nobody watches would turn a working peer into a handshake
// failure on a random morning.
func generateCert() (tls.Certificate, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	template := x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "KiChat peer"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(10, 0, 0),
		// Signature only: this leaf signs nothing, and a certificate that claims it
		// could issue others is a claim nothing checks and nothing needs.
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	raw := append(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})...,
	)
	cert, err := tls.X509KeyPair(raw, raw)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	return cert, raw, nil
}

// Fingerprint is the value a guest pins: the SHA-256 of the certificate's
// subject public key, hex encoded.
//
// It is the key rather than the whole certificate because that is what the
// pinning check compares — a re-issued certificate for the same key still
// identifies the same peer, while a different key does not.
func Fingerprint(chain [][]byte) (string, error) {
	if len(chain) == 0 {
		return "", fmt.Errorf("peer certificate: empty chain")
	}
	cert, err := x509.ParseCertificate(chain[0])
	if err != nil {
		return "", fmt.Errorf("peer certificate: %w", err)
	}
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(sum[:]), nil
}

// GroupFingerprint breaks a fingerprint into groups of four characters, which is
// the form a person compares on two screens. Comparison, not reading, is the
// point: the grouping only has to make the two strings checkable at a glance.
func GroupFingerprint(fingerprint string) string {
	fingerprint = NormaliseFingerprint(fingerprint)
	if len(fingerprint) < 16 {
		return fingerprint
	}
	parts := make([]string, 0, (len(fingerprint)+3)/4)
	for i := 0; i < len(fingerprint); i += 4 {
		end := i + 4
		if end > len(fingerprint) {
			end = len(fingerprint)
		}
		parts = append(parts, fingerprint[i:end])
	}
	return strings.Join(parts, " ")
}

// NormaliseFingerprint makes the spellings a user can paste comparable: the
// grouped display form, upper case, and colons are all accepted, because the one
// thing this value must never do is fail a comparison over punctuation.
func NormaliseFingerprint(fingerprint string) string {
	fingerprint = strings.ToLower(fingerprint)
	replacer := strings.NewReplacer(" ", "", ":", "", "-", "", "\u00a0", "")
	return replacer.Replace(strings.TrimSpace(fingerprint))
}
