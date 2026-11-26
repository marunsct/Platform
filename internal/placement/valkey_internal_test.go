// SPDX-License-Identifier: Apache-2.0

package placement

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"math/big"
	"slices"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/store"
)

// TestValkeyTLS: "verify-full" refuses a server whose certificate it cannot verify, and sends it no password;
// "require" encrypts without verifying.
func TestValkeyTLS(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"},
		DNSNames: []string{"localhost"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	l, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{MinVersion: tls.VersionTLS12,
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	received := make(chan int, 8)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				b := make([]byte, 1024)
				n, _ := c.Read(b)
				received <- n
				if n > 0 {
					_, _ = io.WriteString(c, "+OK\r\n")
				}
			}()
		}
	}()
	for mode, accepted := range map[string]bool{"verify-full": false, "require": true, "disable": false} {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		c, err := dialValkey(ctx, store.InstanceAdmin{User: "admin", Password: "secret", SSLMode: mode},
			l.Addr().String(), "localhost")
		cancel()
		if (err == nil) != accepted {
			t.Errorf("%s: %v", mode, err)
		}
		if err == nil {
			c.Close()
		}
		if n := <-received; mode == "verify-full" && n != 0 {
			t.Errorf("verify-full sent %d bytes to a server it did not verify", n)
		}
	}
}

// TestParseClusterNodes reads the node list as Redis 7 and Valkey give it.
func TestParseClusterNodes(t *testing.T) {
	got := parseClusterNodes(`a 10.0.0.1:6379@16379 myself,master - 0 0 1 connected 0-5460
b 10.0.0.2:6380@16380,node-b.internal master,fail - 0 0 2 connected
c [fd00::3]:6379@16379,,shard-id=abc slave a 0 0 1 connected
d :0@0 master,noaddr - 0 0 0 disconnected
e 10.0.0.5:6379@16379 handshake - 0 0 0 connected
`)
	want := []clusterNode{
		{host: "10.0.0.1", port: "6379", serverName: "10.0.0.1", myself: true, primary: true},
		{host: "10.0.0.2", port: "6380", serverName: "node-b.internal", primary: true},
		{host: "fd00::3", port: "6379", serverName: "fd00::3"},
		{primary: true},
	}
	if !slices.Equal(got, want) {
		t.Errorf("%+v", got)
	}
}
