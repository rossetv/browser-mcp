// Command bare is the first version of the gate, to try from a phone on the same
// Wi-Fi whether signing in works. deploy/bare/try.sh runs it.
//
//	bare             serve the person's page
//	bare open <url>  open another page in the browser
//	bare sample      the proxy with a made-up site, for the self-test
//	bare phone       a headless phone, for the self-test
package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"browser-mcp/internal/wire"
)

const (
	handURL = "http://browser:7000"
	listen  = ":8443"
	// try.sh takes everything down after an hour; this is for when it cannot.
	lifetime = 65 * time.Minute
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	var err error
	switch args := os.Args[1:]; {
	case len(args) == 0:
		err = serve(ctx)
	case args[0] == "open" && len(args) == 2:
		err = openPage(ctx, args[1])
	case args[0] == "sample":
		err = sample(ctx)
	case args[0] == "phone":
		err = phoneTest(ctx, args[1:])
	default:
		err = errors.New("unknown command")
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, "bare:", err)
		os.Exit(1)
	}
}

func say(s string) { fmt.Println(s) }

// openPage is `bare open`: another page in the browser, once Chrome can take it.
func openPage(ctx context.Context, url string) error {
	ctx, cancel := context.WithTimeout(ctx, claudeTimeout)
	defer cancel()
	if err := waitUp(ctx, handURL); err != nil {
		return err
	}
	return post(ctx, handURL+"/open", wire.OpenRequest{URL: url})
}

// waitUp waits until hand says Chrome is up.
func waitUp(ctx context.Context, hand string) error {
	for {
		if s, err := stateOf(ctx, hand); err == nil && s.Chrome == wire.ChromeUp {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func stateOf(ctx context.Context, hand string) (s wire.State, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, hand+"/state", nil)
	if err != nil {
		return s, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return s, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return s, fmt.Errorf("status %d", res.StatusCode)
	}
	return s, json.NewDecoder(res.Body).Decode(&s)
}

func serve(ctx context.Context) error {
	address, secret, first := os.Getenv("BARE_ADDR"), os.Getenv("BARE_SECRET"), os.Getenv("BARE_FIRST")
	ip, _, err := net.SplitHostPort(address)
	if err != nil || len(secret) < 32 || first == "" {
		return errors.New("BARE_ADDR, BARE_SECRET and BARE_FIRST must be set")
	}
	cert, err := certificate(net.ParseIP(ip), time.Now())
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, lifetime)
	defer cancel()

	g := newGate(handURL, address, secret, say)
	go g.watch(ctx)
	say("bare: waiting for Chrome")
	for try := 1; ; try++ {
		if err = g.open(ctx, first); err == nil || ctx.Err() != nil || try == 3 {
			break
		}
		time.Sleep(3 * time.Second)
	}
	if ctx.Err() != nil {
		return nil
	}
	if err != nil {
		// The site may still answer on a reload from the phone's side.
		say("bare: the first page did not load: " + err.Error())
	}

	server := &http.Server{
		Addr:              listen,
		Handler:           g.handler(),
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 10 * time.Second,
		// A failed handshake would log the caller's address.
		ErrorLog: log.New(io.Discard, "", 0),
		// Plain HTTP/1.1: the page's sockets are not offered over HTTP/2.
		Protocols: new(http.Protocols),
	}
	server.Protocols.SetHTTP1(true)
	listener, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	context.AfterFunc(ctx, func() { _ = server.Close() })
	say("bare: ready")
	if err := server.ServeTLS(listener, "", ""); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// certificate makes one for this run alone, for the address the phone uses.
func certificate(ip net.IP, now time.Time) (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(now.UnixNano()),
		Subject:      pkix.Name{CommonName: "browser-mcp test"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{ip},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}

// post sends one of hand's calls, all of which answer 204.
func post(ctx context.Context, url string, body any) error {
	var b []byte
	if body != nil {
		var err error
		if b, err = json.Marshal(body); err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		return fmt.Errorf("status %d", res.StatusCode)
	}
	return nil
}
