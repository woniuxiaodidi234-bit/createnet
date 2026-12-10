// Package tlspin computes and verifies SPKI SHA-256 public key pins in the
// format used by curl's --pinnedpubkey ("sha256//BASE64").
package tlspin

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
)

// Pin returns the pin of a certificate.
func Pin(cert *x509.Certificate) string {
	h := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return "sha256//" + base64.StdEncoding.EncodeToString(h[:])
}

// ClientConfig returns a TLS config that accepts exactly the certificate
// whose public key matches pin (CA validation is replaced by the pin).
// An empty pin returns nil (use normal CA validation).
func ClientConfig(pin string) *tls.Config {
	if pin == "" {
		return nil
	}
	return &tls.Config{
		InsecureSkipVerify: true, // replaced by the pin check below
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) == 0 {
				return errors.New("汇总端没有提供证书")
			}
			cert, err := x509.ParseCertificate(rawCerts[0])
			if err != nil {
				return err
			}
			if got := Pin(cert); got != pin {
				return fmt.Errorf("汇总端证书指纹不匹配（期望 %s，实际 %s）", pin, got)
			}
			return nil
		},
		MinVersion: tls.VersionTLS12,
	}
}
