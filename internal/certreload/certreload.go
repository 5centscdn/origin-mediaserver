// Package certreload serves a TLS certificate from files and picks up a
// renewed pair without a restart.
//
// HTTPS and RTMPS (cmd/server/main.go) share one Reloader. On the Nimble
// boxes the cert is the wildcard Nimble itself uses (/etc/nimble/ssl/...),
// renewed by Let's Encrypt every ~60 days and replaced in place. Loading
// the files once at startup would serve the expired cert after renewal
// until a restart, and a restart drops every publisher.
//
// The files are checked at most once per interval, from a TLS handshake
// (no goroutine). A change in either file's mtime or size triggers a load.
// A pair that fails to load (cert written but key not yet, a mismatched
// pair) is logged and the previous cert keeps being served; the next check
// tries again.
package certreload

import (
	"crypto/tls"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"
)

// DefaultInterval is how often the files are re-checked.
const DefaultInterval = time.Minute

// Reloader serves the cert/key pair at CertFile/KeyFile.
type Reloader struct {
	certFile, keyFile string
	interval          time.Duration
	now               func() time.Time

	mu        sync.Mutex
	cert      *tls.Certificate
	stamp     string // mtime+size of both files at the last load attempt
	lastCheck time.Time
}

// New loads the pair once; it fails if the initial load fails, so a bad
// path is reported at startup rather than on the first handshake.
func New(certFile, keyFile string, interval time.Duration) (*Reloader, error) {
	if interval <= 0 {
		interval = DefaultInterval
	}
	r := &Reloader{certFile: certFile, keyFile: keyFile, interval: interval, now: time.Now}
	stamp, err := r.fileStamp()
	if err != nil {
		return nil, err
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("load TLS cert: %w", err)
	}
	r.cert, r.stamp, r.lastCheck = &cert, stamp, r.now()
	return r, nil
}

// GetCertificate is a tls.Config.GetCertificate callback.
func (r *Reloader) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if now := r.now(); now.Sub(r.lastCheck) >= r.interval {
		r.lastCheck = now
		r.maybeReload()
	}
	return r.cert, nil
}

// TLSConfig returns a config that serves the current cert.
func (r *Reloader) TLSConfig() *tls.Config {
	return &tls.Config{GetCertificate: r.GetCertificate}
}

func (r *Reloader) maybeReload() {
	stamp, err := r.fileStamp()
	if err != nil {
		slog.Warn("TLS cert check failed; keeping current cert", "err", err)
		return
	}
	if stamp == r.stamp {
		return
	}
	r.stamp = stamp // retried only after the files change again
	cert, err := tls.LoadX509KeyPair(r.certFile, r.keyFile)
	if err != nil {
		slog.Warn("TLS cert changed but failed to load; keeping current cert", "cert", r.certFile, "err", err)
		r.stamp = "" // a half-written pair: try again next interval
		return
	}
	r.cert = &cert
	slog.Info("TLS cert reloaded", "cert", r.certFile)
}

func (r *Reloader) fileStamp() (string, error) {
	var s string
	for _, f := range []string{r.certFile, r.keyFile} {
		fi, err := os.Stat(f)
		if err != nil {
			return "", err
		}
		s += fmt.Sprintf("%d:%d;", fi.ModTime().UnixNano(), fi.Size())
	}
	return s, nil
}
