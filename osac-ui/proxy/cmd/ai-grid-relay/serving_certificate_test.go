package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestServingCertificateSurvivesAndReloadsSecretRotation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	firstCert, firstKey := testServingPair(t, 1)
	secondCert, secondKey := testServingPair(t, 2)
	write := func(path string, contents []byte) {
		t.Helper()
		if err := os.WriteFile(path, contents, 0600); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := loadServingCertificate(certPath, keyPath); err == nil {
		t.Fatal("missing startup key pair was accepted")
	}
	write(certPath, firstCert)
	write(keyPath, firstKey)
	getCertificate, err := loadServingCertificate(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	check := func(want []byte) {
		t.Helper()
		certificate, err := getCertificate(nil)
		block, _ := pem.Decode(want)
		if err != nil || !bytes.Equal(certificate.Certificate[0], block.Bytes) {
			t.Fatalf("unexpected serving certificate: %v", err)
		}
	}

	check(firstCert)
	write(certPath, secondCert)
	check(firstCert)
	write(keyPath, secondKey)
	check(secondCert)
}

func testServingPair(t *testing.T, serial int64) ([]byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		NotBefore:    now.Add(-time.Minute),
		NotAfter:     now.Add(time.Hour),
	}
	cert, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	privateKey, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateKey})
}
