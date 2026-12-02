// SPDX-License-Identifier: Apache-2.0

package placement

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"testing"
)

// TestSCRAMVerifier checks the verifier against the exchange of RFC 7677 §3: the stored key it holds must turn the
// client's proof back into a key that hashes to it, and the server key must give the server's signature.
func TestSCRAMVerifier(t *testing.T) {
	b64 := base64.StdEncoding
	salt, err := b64.DecodeString("W22ZaJ0SNY7soEsUEjb6gQ==")
	if err != nil {
		t.Fatal(err)
	}
	v, err := scramWithSalt("pencil", salt)
	if err != nil {
		t.Fatal(err)
	}
	keys, ok := strings.CutPrefix(v, "SCRAM-SHA-256$4096:W22ZaJ0SNY7soEsUEjb6gQ==$")
	storedText, serverText, two := strings.Cut(keys, ":")
	if !ok || !two {
		t.Fatalf("verifier %q", v)
	}
	stored, err1 := b64.DecodeString(storedText)
	server, err2 := b64.DecodeString(serverText)
	proof, err3 := b64.DecodeString("dHzbZapWIk4jUhN+Ute9ytag9zjfMHgsqmmiz7AndVQ=")
	if err1 != nil || err2 != nil || err3 != nil {
		t.Fatal(err1, err2, err3)
	}
	const message = "n=user,r=rOprNGfwEbeRWgbNEkqO," +
		"r=rOprNGfwEbeRWgbNEkqO%hvYDpWUa2RaTCAfuxFIlj)hNlF$k0,s=W22ZaJ0SNY7soEsUEjb6gQ==,i=4096," +
		"c=biws,r=rOprNGfwEbeRWgbNEkqO%hvYDpWUa2RaTCAfuxFIlj)hNlF$k0"
	sign := func(key []byte) []byte {
		m := hmac.New(sha256.New, key)
		m.Write([]byte(message))
		return m.Sum(nil)
	}
	clientKey := sign(stored)
	for i := range clientKey {
		clientKey[i] ^= proof[i]
	}
	if sum := sha256.Sum256(clientKey); !hmac.Equal(sum[:], stored) {
		t.Error("the stored key does not accept the proof of RFC 7677")
	}
	if got := b64.EncodeToString(sign(server)); got != "6rriTRBi23WpRR/wtup+mMhUZUn/dB5nLTJRsjl95G4=" {
		t.Errorf("server signature %s", got)
	}
	first, err := scramVerifier("pencil")
	if err != nil {
		t.Fatal(err)
	}
	second, err := scramVerifier("pencil")
	if err != nil || first == second || first == v {
		t.Errorf("the salt is not new each time: %q %q %v", first, second, err)
	}
}
