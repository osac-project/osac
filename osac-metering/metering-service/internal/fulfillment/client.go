/*
Copyright (c) 2026 Red Hat, Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in
compliance with the License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package fulfillment

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	grpcoauth "google.golang.org/grpc/credentials/oauth"
	"google.golang.org/grpc/status"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const tokenRequestTimeout = 2 * time.Second

// Config contains the endpoint and OAuth client credentials for Fulfillment.
type Config struct {
	Address          string
	TokenURL         string
	ClientID         string
	ClientSecretFile string
	CACertFile       string
}

// Client reads the active billing assignment through Fulfillment's private API.
type Client struct {
	conn        *grpc.ClientConn
	assignments privatev1.TenantBillingAssignmentsClient
}

// NewClient returns nil when the optional Fulfillment connection is not configured.
func NewClient(cfg Config) (*Client, error) {
	if cfg.Address == "" && cfg.TokenURL == "" && cfg.ClientSecretFile == "" {
		return nil, nil
	}
	if strings.TrimSpace(cfg.Address) == "" || strings.TrimSpace(cfg.ClientID) == "" ||
		strings.TrimSpace(cfg.ClientSecretFile) == "" || !validTokenURL(cfg.TokenURL) {
		return nil, errors.New("fulfillment client configuration is incomplete")
	}

	secret, err := os.ReadFile(cfg.ClientSecretFile)
	if err != nil {
		return nil, errors.New("fulfillment client secret is unavailable")
	}
	clientSecret := strings.TrimRight(string(secret), "\r\n")
	if clientSecret == "" {
		return nil, errors.New("fulfillment client secret is empty")
	}

	rootCAs, err := loadRootCAs(cfg.CACertFile)
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: rootCAs, MinVersion: tls.VersionTLS13}
	httpClient := &http.Client{
		Transport: transport,
		Timeout:   tokenRequestTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	tokenContext := context.WithValue(context.Background(), oauth2.HTTPClient, httpClient)
	tokens := (&clientcredentials.Config{
		ClientID:     cfg.ClientID,
		ClientSecret: clientSecret,
		TokenURL:     cfg.TokenURL,
		EndpointParams: url.Values{
			"audience": {"osac-api"},
		},
	}).TokenSource(tokenContext)
	conn, err := grpc.NewClient(
		cfg.Address,
		grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
			RootCAs: rootCAs, MinVersion: tls.VersionTLS13,
		})),
		grpc.WithPerRPCCredentials(grpcoauth.TokenSource{TokenSource: tokens}),
	)
	if err != nil {
		return nil, errors.New("failed to create Fulfillment gRPC client")
	}
	return newClient(conn), nil
}

func validTokenURL(raw string) bool {
	endpoint, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && endpoint.Scheme == "https" && endpoint.Host != "" && endpoint.User == nil &&
		endpoint.RawQuery == "" && endpoint.Fragment == ""
}

func loadRootCAs(path string) (*x509.CertPool, error) {
	if path == "" {
		return nil, nil
	}
	pem, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("fulfillment CA bundle is unavailable")
	}
	roots, err := x509.SystemCertPool()
	if err != nil || roots == nil {
		roots = x509.NewCertPool()
	}
	if !roots.AppendCertsFromPEM(pem) {
		return nil, errors.New("fulfillment CA bundle contains no certificates")
	}
	return roots, nil
}

func newClient(conn *grpc.ClientConn) *Client {
	return &Client{
		conn:        conn,
		assignments: privatev1.NewTenantBillingAssignmentsClient(conn),
	}
}

// GetActiveBillingAssignment returns the connected assignment token, or an empty value when
// Fulfillment reports that no eligible assignment exists.
func (c *Client) GetActiveBillingAssignment(ctx context.Context, tenantID string) (string, error) {
	response, err := c.assignments.GetActiveBillingAssignment(ctx,
		privatev1.TenantBillingAssignmentsGetActiveBillingAssignmentRequest_builder{TenantId: tenantID}.Build())
	if status.Code(err) == codes.NotFound {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("fulfillment assignment read failed with gRPC code %s", status.Code(err))
	}
	return response.GetExternalBillingAccountId(), nil
}

// Close closes the Fulfillment connection.
func (c *Client) Close() error {
	if c == nil || c.conn == nil {
		return nil
	}
	return c.conn.Close()
}
