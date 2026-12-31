/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/IBM/sarama"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/credentials/oauth"

	"github.com/osac-project/osac/osac-notifications/internal/cevent"
	"github.com/osac-project/osac/osac-notifications/internal/consumer"
	"github.com/osac-project/osac/osac-notifications/internal/dlq"
	"github.com/osac-project/osac/osac-notifications/internal/drain"
	"github.com/osac-project/osac/osac-notifications/internal/fanout"
	"github.com/osac-project/osac/osac-notifications/internal/grant"
	"github.com/osac-project/osac/osac-notifications/internal/ingest"
	"github.com/osac-project/osac/osac-notifications/internal/intent"
	"github.com/osac-project/osac/osac-notifications/internal/kafka"
	"github.com/osac-project/osac/osac-notifications/internal/match"
	"github.com/osac-project/osac/osac-notifications/internal/webhook"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const tokenHTTPTimeout = 30 * time.Second

func main() {
	var (
		kafkaBrokers = flag.String("kafka-brokers", envOr("KAFKA_BROKERS", "localhost:9092"), "Comma-separated Kafka brokers")
		kafkaGroup   = flag.String("kafka-group", envOr("KAFKA_CONSUMER_GROUP", consumer.GroupID), "Kafka consumer group")
		kafkaTLS     = flag.Bool("kafka-tls", envOr("KAFKA_TLS_ENABLED", "true") != "false",
			"Enable TLS for Kafka (default true; set KAFKA_TLS_ENABLED=false for local plaintext)")
		kafkaTLSCACert = flag.String("kafka-tls-ca-cert", envOr("KAFKA_TLS_CA_CERT", ""),
			"Path to Kafka CA certificate (empty = system CAs)")
		kafkaSASLUser = flag.String("kafka-sasl-username", envOr("KAFKA_SASL_USERNAME", ""),
			"SASL/SCRAM-SHA-512 username")
		kafkaSASLPassFile = flag.String("kafka-sasl-password-file", envOr("KAFKA_SASL_PASSWORD_FILE", ""),
			"Path to file containing the SASL password")
		kafkaTopicPrefix = flag.String("kafka-topic-prefix", envOr("KAFKA_TOPIC_PREFIX", cevent.DefaultTopicPrefix),
			"Ingest topic prefix; must match the KafkaUser ACLs and the fulfillment event publisher")
		dbURL         = flag.String("db-url", os.Getenv("DATABASE_URL"), "Postgres URL for notification_intent")
		grpcAddr      = flag.String("fulfillment-grpc", envOr("FULFILLMENT_GRPC", "localhost:8000"), "Private fulfillment gRPC address")
		grpcPlaintext = flag.Bool("fulfillment-grpc-plaintext", envOr("FULFILLMENT_GRPC_PLAINTEXT", "false") == "true", "Use insecure gRPC")
		grpcClientID  = flag.String("fulfillment-client-id", envOr("FULFILLMENT_CLIENT_ID", ""),
			"OAuth2 client ID for fulfillment-service authentication")
		grpcClientSecretFile = flag.String("fulfillment-client-secret-file", envOr("FULFILLMENT_CLIENT_SECRET_FILE", ""),
			"Path to OAuth2 client secret file for fulfillment-service authentication")
		grpcIssuerURL = flag.String("fulfillment-issuer-url", envOr("FULFILLMENT_ISSUER_URL", ""),
			"Keycloak issuer URL for client_credentials token exchange")
		grpcToken = flag.String("fulfillment-token", os.Getenv("FULFILLMENT_TOKEN"),
			"Static bearer token for local use only (prefer client_credentials flags)")
		sessionInterval = flag.Duration("session-interval", consumer.DefaultSessionInterval,
			"Bound one Kafka consume session so newly created tenant topics are rediscovered")
		drainInterval = flag.Duration("intent-drain-interval", 5*time.Second, "How often to drain pending notification_intent rows")
	)
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if err := cevent.ValidateTopicPrefix(*kafkaTopicPrefix); err != nil {
		logger.Error("kafka topic prefix", slog.Any("error", err))
		os.Exit(1)
	}
	if *dbURL == "" {
		logger.Error("db-url / DATABASE_URL is required")
		os.Exit(1)
	}

	tokenSource, err := fulfillmentTokenSource(context.Background(), *grpcClientID, *grpcClientSecretFile, *grpcIssuerURL, *grpcToken)
	if err != nil {
		logger.Error("fulfillment auth", slog.Any("error", err))
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := pgxpool.New(ctx, *dbURL)
	if err != nil {
		logger.Error("connect postgres", slog.Any("error", err))
		os.Exit(1)
	}
	defer pool.Close()

	conn, err := dialFulfillment(ctx, *grpcAddr, *grpcPlaintext, tokenSource)
	if err != nil {
		logger.Error("dial fulfillment", slog.Any("error", err))
		os.Exit(1)
	}
	defer func() { _ = conn.Close() }()

	saramaConfig := sarama.NewConfig()
	saramaConfig.Version = sarama.V3_9_0_0
	saramaConfig.Consumer.Group.Rebalance.GroupStrategies = []sarama.BalanceStrategy{sarama.NewBalanceStrategyRange()}
	saramaConfig.Consumer.Offsets.Initial = sarama.OffsetOldest
	saramaConfig.Consumer.Offsets.AutoCommit.Enable = true
	saramaConfig.Producer.Return.Successes = true
	saramaConfig.Producer.RequiredAcks = sarama.WaitForAll

	kafkaCfg := kafka.Config{
		TLSEnabled:   *kafkaTLS,
		TLSCACert:    *kafkaTLSCACert,
		SASLUser:     *kafkaSASLUser,
		SASLPassFile: *kafkaSASLPassFile,
	}
	if err := kafkaCfg.ApplyTo(saramaConfig); err != nil {
		logger.Error("kafka TLS/SASL config", slog.Any("error", err))
		os.Exit(1)
	}

	brokers := splitCSV(*kafkaBrokers)
	client, err := sarama.NewClient(brokers, saramaConfig)
	if err != nil {
		logger.Error("kafka client", slog.Any("error", err))
		os.Exit(1)
	}
	defer func() { _ = client.Close() }()

	producer, err := sarama.NewSyncProducerFromClient(client)
	if err != nil {
		logger.Error("kafka producer", slog.Any("error", err))
		os.Exit(1)
	}
	defer func() { _ = producer.Close() }()

	group, err := sarama.NewConsumerGroupFromClient(*kafkaGroup, client)
	if err != nil {
		logger.Error("kafka consumer group", slog.Any("error", err))
		os.Exit(1)
	}
	defer func() { _ = group.Close() }()

	deadLetter, err := dlq.NewKafkaPublisher().
		SetProducer(producer).
		SetTopicPrefix(*kafkaTopicPrefix).
		Build()
	if err != nil {
		logger.Error("build dlq publisher", slog.Any("error", err))
		os.Exit(1)
	}
	intents := intent.NewStore(pool)
	usersClient := privatev1.NewUsersClient(conn)
	resolver := grant.NewAnnouncementResolver(usersClient)
	inbox := fanout.NewInbox(logger, privatev1.NewNotificationsClient(conn)).
		WithAnnouncementResolver(resolver)
	subsClient := privatev1.NewNotificationSubscriptionsClient(conn)
	deliveriesClient := privatev1.NewNotificationSubscriptionDeliveriesClient(conn)
	matcher := match.New(logger, subsClient, deliveriesClient)
	processor := fanout.NewProcessor(logger, inbox, deadLetter).WithMatcher(matcher)
	pipeline, err := ingest.New().
		SetLogger(logger).
		SetGrants(grant.DefaultMap).
		SetIntents(intents).
		SetProcessor(processor).
		SetDeadLetter(deadLetter).
		SetTopicPrefix(*kafkaTopicPrefix).
		Build()
	if err != nil {
		logger.Error("build ingest pipeline", slog.Any("error", err))
		os.Exit(1)
	}
	handler, err := consumer.NewHandler().
		SetLogger(logger).
		SetPipeline(pipeline).
		SetTopicPrefix(*kafkaTopicPrefix).
		Build()
	if err != nil {
		logger.Error("build consumer handler", slog.Any("error", err))
		os.Exit(1)
	}
	intentDrain := drain.New(logger, intents, processor, *drainInterval)
	secretsClient := privatev1.NewSecretsClient(conn)
	webhookWorker := webhook.NewWorker(logger, deliveriesClient, subsClient, secretsClient, intents, *drainInterval)

	logger.Info("osac-notifications starting",
		slog.String("group", *kafkaGroup),
		slog.Int("broker_count", len(brokers)),
	)

	// Wait for drain, webhook worker, and consumer before deferred Close of the
	// producer/client — otherwise a late SendMessage can panic on a closed channel.
	var workers sync.WaitGroup
	workers.Go(func() {
		intentDrain.Run(ctx)
	})
	workers.Go(func() {
		webhookWorker.Run(ctx)
	})

	errCh := make(chan error, 1)
	workers.Go(func() {
		errCh <- consumer.RunSessions(ctx, logger, group, handler, func(context.Context) ([]string, error) {
			return consumer.DiscoverIngestTopics(*kafkaTopicPrefix, client)
		}, *sessionInterval)
	})

	select {
	case <-ctx.Done():
		logger.Info("shutdown signal received")
	case err := <-errCh:
		if err != nil && ctx.Err() == nil {
			logger.Error("consumer stopped", slog.Any("error", err))
			stop()
			workers.Wait()
			os.Exit(1)
		}
	}
	workers.Wait()
}

func fulfillmentTokenSource(
	ctx context.Context, clientID, clientSecretFile, issuerURL, staticToken string,
) (oauth2.TokenSource, error) {
	credCount := 0
	for _, v := range []string{clientID, clientSecretFile, issuerURL} {
		if v != "" {
			credCount++
		}
	}
	switch {
	case credCount == 3:
		return newClientCredentialsTokenSource(ctx, clientID, clientSecretFile, issuerURL, nil)
	case credCount > 0:
		return nil, errors.New("fulfillment-client-id, fulfillment-client-secret-file, and fulfillment-issuer-url are all required together")
	case staticToken != "":
		return oauth2.StaticTokenSource(&oauth2.Token{AccessToken: staticToken}), nil
	default:
		return nil, errors.New("set fulfillment client_credentials flags (preferred) or fulfillment-token for local use")
	}
}

func dialFulfillment(ctx context.Context, addr string, plaintext bool, tokenSource oauth2.TokenSource) (*grpc.ClientConn, error) {
	tokenCreds := oauth.TokenSource{TokenSource: tokenSource}
	opts := []grpc.DialOption{}
	if plaintext {
		// Allow bearer auth on plaintext for local use only.
		opts = append(opts,
			grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithPerRPCCredentials(insecureToken{PerRPCCredentials: tokenCreds}),
		)
	} else {
		opts = append(opts,
			grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12})),
			grpc.WithPerRPCCredentials(tokenCreds),
		)
	}
	return grpc.DialContext(ctx, addr, opts...)
}

// insecureToken allows bearer credentials on plaintext gRPC.
type insecureToken struct {
	credentials.PerRPCCredentials
}

func (insecureToken) RequireTransportSecurity() bool { return false }

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func splitCSV(v string) []string {
	parts := strings.Split(v, ",")
	out := parts[:0]
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// newClientCredentialsTokenSource reads the client secret from a file and
// returns an oauth2.TokenSource that uses the OAuth2 client_credentials grant
// to obtain and refresh access tokens from the issuer's token endpoint.
func newClientCredentialsTokenSource(
	ctx context.Context,
	clientID, clientSecretFile, issuerURL string,
	tlsConfig *tls.Config,
) (oauth2.TokenSource, error) {
	data, err := os.ReadFile(clientSecretFile)
	if err != nil {
		return nil, fmt.Errorf("reading client secret file %s: %w", clientSecretFile, err)
	}
	secret := strings.TrimSpace(string(data))
	if secret == "" {
		return nil, fmt.Errorf("client secret file %s is empty", clientSecretFile)
	}

	tokenURL, err := buildTokenURL(issuerURL)
	if err != nil {
		return nil, fmt.Errorf("building token URL: %w", err)
	}

	httpClient := newTokenHTTPClient(tlsConfig)
	ctx = context.WithValue(ctx, oauth2.HTTPClient, httpClient)

	cfg := &clientcredentials.Config{
		ClientID:     clientID,
		ClientSecret: secret,
		TokenURL:     tokenURL,
	}
	return cfg.TokenSource(ctx), nil
}

func newTokenHTTPClient(tlsConfig *tls.Config) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if tlsConfig == nil {
		tlsConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	transport.TLSClientConfig = tlsConfig.Clone()
	return &http.Client{
		Transport: transport,
		Timeout:   tokenHTTPTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("refusing token redirect")
		},
	}
}

// buildTokenURL constructs the Keycloak token endpoint URL from the issuer URL.
func buildTokenURL(issuerURL string) (string, error) {
	parsed, err := url.Parse(issuerURL)
	if err != nil {
		return "", fmt.Errorf("invalid issuer URL: %w", err)
	}
	if parsed.Scheme != "https" || parsed.Host == "" {
		return "", fmt.Errorf("issuer URL must be an absolute HTTPS URL")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("issuer URL must not contain a query or fragment")
	}

	tokenURL, err := url.JoinPath(parsed.String(), "protocol/openid-connect/token")
	if err != nil {
		return "", fmt.Errorf("building token URL path: %w", err)
	}
	return tokenURL, nil
}
