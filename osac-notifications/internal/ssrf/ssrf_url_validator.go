/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package ssrf

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrHostLookup is a transient DNS failure during SSRF checks.
var ErrHostLookup = errors.New("url host lookup failed")

const defaultDNSLookupTimeout = 5 * time.Second

// URLValidatorBuilder contains the data and logic needed to create a URLValidator.
type URLValidatorBuilder struct {
	dnsLookupFunc func(ctx context.Context, host string) ([]net.IPAddr, error)
	dnsTimeout    time.Duration
}

// URLValidator enforces HTTPS URL SSRF policy.
type URLValidator struct {
	dnsLookupFunc func(ctx context.Context, host string) ([]net.IPAddr, error)
	dnsTimeout    time.Duration
}

// NewURLValidator creates a builder.
func NewURLValidator() *URLValidatorBuilder {
	return &URLValidatorBuilder{}
}

// SetDNSLookupFunc sets the hostname resolver. Optional. Defaults to
// net.DefaultResolver.LookupIPAddr.
func (b *URLValidatorBuilder) SetDNSLookupFunc(
	value func(ctx context.Context, host string) ([]net.IPAddr, error),
) *URLValidatorBuilder {
	b.dnsLookupFunc = value
	return b
}

// SetDNSLookupTimeout sets the DNS lookup timeout when the parent context has
// no deadline. Optional. Defaults to five seconds.
func (b *URLValidatorBuilder) SetDNSLookupTimeout(value time.Duration) *URLValidatorBuilder {
	b.dnsTimeout = value
	return b
}

// Build creates the URL validator.
func (b *URLValidatorBuilder) Build() (*URLValidator, error) {
	if b == nil {
		return nil, errors.New("builder is required")
	}
	lookup := b.dnsLookupFunc
	if lookup == nil {
		lookup = net.DefaultResolver.LookupIPAddr
	}
	timeout := b.dnsTimeout
	if timeout <= 0 {
		timeout = defaultDNSLookupTimeout
	}
	return &URLValidator{
		dnsLookupFunc: lookup,
		dnsTimeout:    timeout,
	}, nil
}

// ValidateURL enforces HTTPS-only SSRF policy. Userinfo is rejected (for
// example https://user:pass@host/path), and the hostname must resolve only to
// public addresses.
func (v *URLValidator) ValidateURL(ctx context.Context, raw string) error {
	if v == nil {
		return fmt.Errorf("URL validator is required")
	}
	_, err := v.lookupPublicIPsForURL(ctx, raw)
	return err
}

func (v *URLValidator) lookupPublicIPsForURL(ctx context.Context, raw string) ([]net.IP, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, fmt.Errorf("url is required")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid url: %w", err)
	}
	if parsed.Scheme != "https" {
		return nil, fmt.Errorf("url must use https")
	}
	if parsed.Host == "" {
		return nil, fmt.Errorf("url host is required")
	}
	if parsed.User != nil {
		return nil, fmt.Errorf("url must not contain userinfo")
	}
	host := parsed.Hostname()
	if host == "" {
		return nil, fmt.Errorf("url host is required")
	}
	return v.lookupPublicIPs(ctx, host)
}

func (v *URLValidator) lookupPublicIPs(ctx context.Context, host string) ([]net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		if v.isBlockedIP(ip) {
			return nil, fmt.Errorf("url host is not a public address")
		}
		return []net.IP{ip}, nil
	}
	ctx, cancel := v.withDNSDeadline(ctx)
	defer cancel()
	addrs, err := v.dnsLookupFunc(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrHostLookup, err)
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("%w: host did not resolve", ErrHostLookup)
	}
	out := make([]net.IP, 0, len(addrs))
	for _, addr := range addrs {
		if v.isBlockedIP(addr.IP) {
			return nil, fmt.Errorf("url host resolves to a non-public address")
		}
		out = append(out, addr.IP)
	}
	return out, nil
}

func (v *URLValidator) withDNSDeadline(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Deadline(); ok {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, v.dnsTimeout)
}

func (v *URLValidator) isBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() || ip.IsPrivate() {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		// CGNAT 100.64.0.0/10
		if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
			return true
		}
		// Benchmarking 198.18.0.0/15 (RFC 2544)
		if v4[0] == 198 && (v4[1] == 18 || v4[1] == 19) {
			return true
		}
		// Cloud metadata IPv4
		if v4[0] == 169 && v4[1] == 254 && v4[2] == 169 && v4[3] == 254 {
			return true
		}
	}
	return false
}

// NewHTTPClient returns a client that does not follow redirects, ignores HTTP
// proxies, and dials only IPs that pass the SSRF policy. Addresses are re-checked
// at dial time to mitigate DNS rebinding.
func (v *URLValidator) NewHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	dialer := &net.Dialer{Timeout: timeout}
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			Proxy:                 func(*http.Request) (*url.URL, error) { return nil, nil },
			ForceAttemptHTTP2:     false,
			MaxIdleConns:          100,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				return v.dialPublic(ctx, dialer, network, addr)
			},
		},
	}
}

func (v *URLValidator) dialPublic(ctx context.Context, dialer *net.Dialer, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("dial address: %w", err)
	}
	ips, err := v.lookupPublicIPs(ctx, host)
	if err != nil {
		return nil, err
	}
	var firstErr error
	for _, ip := range ips {
		// Re-validate immediately before connect (DNS rebinding defense).
		if v.isBlockedIP(ip) {
			continue
		}
		conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		if firstErr == nil {
			firstErr = dialErr
		}
	}
	if firstErr != nil {
		return nil, firstErr
	}
	return nil, fmt.Errorf("url host has no public address to dial")
}
