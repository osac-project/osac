// Package bind manages isolated, disposable authoritative BIND9 servers
// for DNS contract fixtures. Each server owns a private directory, port,
// zone, journal and ephemeral TSIG key, and is torn down completely on
// Stop. The package has no dependency on external-dns so it stays reusable
// by other consumers.
package bind

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/miekg/dns"
)

const (
	startBudget   = 15 * time.Second
	attemptBudget = 3 * time.Second
	probeTimeout  = 500 * time.Millisecond
	minPort       = 20000
	portRange     = 12768
)

// TSIGKey is an ephemeral TSIG credential for a disposable zone.
type TSIGKey struct {
	Name      string
	Algorithm string
	SecretB64 string
}

// Server manages one isolated authoritative named process.
type Server struct {
	binary  string
	dir     string
	zone    string
	addr    string
	key     TSIGKey
	cmd     *exec.Cmd
	logFile *os.File
	exited  chan struct{}
	waitErr error

	mu      sync.Mutex
	stopped bool
}

// Start launches an isolated authoritative named for zone on loopback and
// returns only after the server answers an authoritative SOA query for it.
func Start(ctx context.Context, zone string) (*Server, error) {
	binary, err := resolveNamed()
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(startBudget)
	var lastErr error
	for attempt := time.Now(); attempt.Before(deadline); attempt = time.Now() {
		s, err := startAttempt(ctx, binary, zone)
		if err == nil {
			return s, nil
		}
		lastErr = err
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return nil, fmt.Errorf("start named for zone %s after retries: %w", zone, lastErr)
}

func startAttempt(ctx context.Context, binary, zone string) (*Server, error) {
	port := minPort + secureRandInt(portRange)
	dir, err := os.MkdirTemp("", "externalip-dns-bind-")
	if err != nil {
		return nil, err
	}
	s := &Server{
		binary: binary,
		dir:    dir,
		zone:   zone,
		addr:   net.JoinHostPort("127.0.0.1", strconv.Itoa(port)),
	}
	if err := s.writeConfig(port); err != nil {
		_ = s.removeFiles()
		return nil, err
	}

	logFile, err := os.Create(dir + "/named.log")
	if err != nil {
		_ = s.removeFiles()
		return nil, err
	}
	s.logFile = logFile
	cmd := exec.Command(binary, "-c", dir+"/named.conf", "-g")
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		_ = s.removeFiles()
		return nil, err
	}
	s.cmd = cmd
	s.exited = make(chan struct{})
	go func() {
		s.waitErr = cmd.Wait()
		close(s.exited)
	}()

	waitCtx, cancel := context.WithTimeout(ctx, attemptBudget)
	defer cancel()
	if err := s.awaitAuthoritative(waitCtx); err != nil {
		// Preserve why named failed before the cleanup deletes its log.
		shutdownErr := s.shutdownProcess()
		logTail := s.readLogTail()
		cleanupErr := s.removeFiles()
		return nil, errors.Join(
			fmt.Errorf("attempt on %s: %w; named log tail: %s", s.addr, err, logTail),
			shutdownErr,
			cleanupErr,
		)
	}
	return s, nil
}

func resolveNamed() (string, error) {
	if bin := os.Getenv("BIND9_BIN"); bin != "" {
		if !strings.ContainsRune(bin, os.PathSeparator) {
			// A bare command name, as the Makefile's check accepts.
			return exec.LookPath(bin)
		}
		info, err := os.Stat(bin)
		if err != nil {
			return "", fmt.Errorf("BIND9_BIN %q: %w", bin, err)
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			return "", fmt.Errorf("BIND9_BIN %q is not an executable file", bin)
		}
		return bin, nil
	}
	return exec.LookPath("named")
}

// readLogTail returns the last bytes of the server's log for failure
// diagnostics, or the read error as a placeholder when unavailable.
func (s *Server) readLogTail() string {
	const maxTail = 2048
	data, err := os.ReadFile(s.dir + "/named.log")
	if err != nil {
		return "unavailable: " + err.Error()
	}
	if len(data) > maxTail {
		data = data[len(data)-maxTail:]
	}
	return string(data)
}

// Version runs the configured named binary's version command and returns
// its output. It reports the resolution or execution failure otherwise.
func Version() string {
	bin, err := resolveNamed()
	if err != nil {
		return "named unavailable: " + err.Error()
	}
	out, err := exec.Command(bin, "-v").Output()
	if err != nil {
		return "named unavailable: " + err.Error()
	}
	return strings.TrimSpace(string(out))
}

func secureRandInt(n int) int {
	v := binary.BigEndian.Uint32(mustRandom(4))
	return int(v % uint32(n))
}

func (s *Server) writeConfig(port int) error {
	keyName := "fixture-key-" + hex.EncodeToString(mustRandom(4))
	secret := base64.StdEncoding.EncodeToString(mustRandom(32))
	s.key = TSIGKey{Name: keyName, Algorithm: "hmac-sha256", SecretB64: secret}

	keyBlock := fmt.Sprintf("key %q {\n  algorithm hmac-sha256;\n  secret %q;\n};\n", keyName, secret)
	conf := fmt.Sprintf(`options {
  directory %q;
  listen-on port %d { 127.0.0.1; };
  listen-on-v6 { none; };
  recursion no;
  dnssec-validation no;
  session-keyfile %q;
  managed-keys-directory %q;
};
controls { };
%s
zone %q {
  type primary;
  file %q;
  allow-update { key %q; };
  allow-transfer { key %q; };
};
`, s.dir, port, s.dir+"/session.key", s.dir, keyBlock, s.zone, s.dir+"/zone.db", keyName, keyName)

	zoneFqdn := dns.Fqdn(s.zone)
	zoneFile := fmt.Sprintf(`$ORIGIN %s
$TTL 60
@ IN SOA ns1.%s hostmaster.%s (
  1 3600 600 86400 60 )
@ IN NS ns1.%s
ns1 IN A 127.0.0.1
`, zoneFqdn, zoneFqdn, zoneFqdn, zoneFqdn)

	if err := os.WriteFile(s.dir+"/named.conf", []byte(conf), 0o600); err != nil {
		return err
	}
	return os.WriteFile(s.dir+"/zone.db", []byte(zoneFile), 0o600)
}

func mustRandom(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand unavailable: " + err.Error())
	}
	return b
}

// Addr returns the host:port the server listens on for DNS.
func (s *Server) Addr() string { return s.addr }

// Zone returns the zone this server is authoritative for.
func (s *Server) Zone() string { return s.zone }

// Key returns the ephemeral TSIG key authorized to update and transfer.
func (s *Server) Key() TSIGKey { return s.key }

// Stop terminates named, reaps the process and removes every file the
// server owns. It is safe to call more than once.
func (s *Server) Stop() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return nil
	}
	s.stopped = true
	err1 := s.shutdownProcess()
	err2 := s.removeFiles()
	if err1 != nil {
		return err1
	}
	return err2
}

func (s *Server) shutdownProcess() error {
	if s.cmd == nil || s.cmd.Process == nil {
		return nil
	}
	_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGTERM)
	select {
	case <-s.exited:
	case <-time.After(5 * time.Second):
		_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGKILL)
		<-s.exited
	}
	if s.logFile != nil {
		_ = s.logFile.Close()
	}
	// Signal termination is the expected shutdown outcome, not a failure.
	var ee *exec.ExitError
	if errors.As(s.waitErr, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return nil
		}
	}
	return s.waitErr
}

func (s *Server) removeFiles() error {
	return os.RemoveAll(s.dir)
}

// authoritative reports whether the server currently answers an
// authoritative, successful SOA query for its zone.
func (s *Server) authoritative(ctx context.Context) error {
	return s.awaitAuthoritative(ctx)
}

func (s *Server) awaitAuthoritative(ctx context.Context) error {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := s.probeSOA(); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("authoritative SOA: %w", ctx.Err())
		case <-s.exited:
			return errors.New("named exited during startup")
		case <-ticker.C:
		}
	}
}

// probeSOA sends one SOA query with recursion disabled and accepts only an
// authoritative success carrying the zone's SOA record.
func (s *Server) probeSOA() error {
	m := new(dns.Msg)
	m.SetQuestion(dns.Fqdn(s.zone), dns.TypeSOA)
	m.RecursionDesired = false
	c := &dns.Client{Timeout: probeTimeout, Net: "udp"}
	resp, _, err := c.Exchange(m, s.addr)
	if err != nil {
		return err
	}
	if !resp.Authoritative || resp.Rcode != dns.RcodeSuccess {
		return fmt.Errorf("SOA probe: rcode %s, aa=%v", dns.RcodeToString[resp.Rcode], resp.Authoritative)
	}
	for _, rr := range resp.Answer {
		if soa, ok := rr.(*dns.SOA); ok && soa.Hdr.Name == dns.Fqdn(s.zone) {
			return nil
		}
	}
	return fmt.Errorf("SOA probe: no SOA in answer")
}
