/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package cevent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	cloudevents "github.com/cloudevents/sdk-go/v2"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	extTenant             = "osactenant"
	extKind               = "kind"
	extSeverity           = "severity"
	extMatchSubscriptions = "osacmatchsubscriptions"

	// DefaultTopicPrefix is the ingest topic prefix shared with the
	// fulfillment event publisher and the KafkaUser ACLs. Installations that
	// override the chart's global.notificationTopicPrefix must pass the same
	// value to the process (KAFKA_TOPIC_PREFIX).
	DefaultTopicPrefix = "osac.notifications."

	// Bound id/source so intent inserts stay within the Postgres index limit.
	MaxIDLen     = 1024
	MaxSourceLen = 1024
)

// The <kind> segments of osac.notification.<kind>.<name>. These are the
// CloudEvent kind attribute values and the source→kind grant keys.
const (
	KindEvent        = "event"
	KindQuota        = "quota"
	KindBilling      = "billing"
	KindAnnouncement = "announcement"
)

// The scope segments an announcement CloudEvent carries in its envelope. They
// drive the recipient resolution: tenant scope reaches the tenant's users,
// platform scope reaches every user.
const (
	ScopeTenant   = "tenant"
	ScopePlatform = "platform"
)

// GrantChecker authorizes a producer source to publish a CloudEvent kind. The
// grant map implements it.
type GrantChecker interface {
	Check(source, kind string) error
}

var typePattern = regexp.MustCompile(`^osac\.notification\.([a-z]+)\.([a-z0-9_]+)$`)

// ValidateTopicPrefix returns an error when prefix cannot be used as the
// ingest topic prefix: it must be non-empty and end with a dot, because the
// tenant is the single dot-free topic segment that follows it.
func ValidateTopicPrefix(prefix string) error {
	switch {
	case prefix == "":
		return errors.New("topic prefix is mandatory")
	case !strings.HasSuffix(prefix, "."):
		return fmt.Errorf("topic prefix %q must end with a dot", prefix)
	}
	return nil
}

// Recipient is an inbox target from CE data.recipients.
type Recipient struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// Resource is an optional typed API object reference from CE data.resource.
type Resource struct {
	Cluster         *LocalRef `json:"cluster,omitempty"`
	ComputeInstance *LocalRef `json:"compute_instance,omitempty"`
	VirtualNetwork  *LocalRef `json:"virtual_network,omitempty"`
	Subnet          *LocalRef `json:"subnet,omitempty"`
	ExternalIP      *LocalRef `json:"external_ip,omitempty"`
	BareMetal       *LocalRef `json:"bare_metal_instance,omitempty"`
}

// LocalRef is a local object reference: the object id and, when the wire
// carried it, the tenant of the referenced object. An empty tenant means the
// accepted event's tenant owns the referenced object.
type LocalRef struct {
	ID     string `json:"id"`
	Tenant string `json:"tenant,omitempty"`
}

// Announcement is the envelope an announcement-kind CloudEvent carries in its
// data: the master announcement the per-user copies belong to, and the scope
// the recipient resolver expands. No other kind may carry it.
type Announcement struct {
	MasterID string `json:"master_id"`
	Scope    string `json:"scope"`
}

// Data is the CloudEvent data payload for notification ingest.
type Data struct {
	Title        string         `json:"title"`
	Description  string         `json:"description,omitempty"`
	Recipients   []Recipient    `json:"recipients,omitempty"`
	Resource     *Resource      `json:"resource,omitempty"`
	Details      map[string]any `json:"details,omitempty"`
	Announcement *Announcement  `json:"announcement,omitempty"`
}

// Accepted is a validated CloudEvent ready for intent storage and fan-out.
type Accepted struct {
	Event     cloudevents.Event
	Tenant    string
	Source    string
	ID        string
	Kind      string
	Type      string
	Severity  string
	Topic     string
	MatchSubs bool
	Data      Data
	Payload   json.RawMessage
}

// TopicMatches reports whether topic is an ingest topic (not DLQ) under prefix.
func TopicMatches(prefix, topic string) bool {
	tenant, ok := strings.CutPrefix(topic, prefix)
	return ok && tenant != "" && !strings.Contains(tenant, ".")
}

// TenantFromTopic extracts the tenant suffix from <prefix><tenant>.
func TenantFromTopic(prefix, topic string) (string, error) {
	tenant, ok := strings.CutPrefix(topic, prefix)
	if !ok {
		return "", fmt.Errorf("topic %q does not use prefix %q", topic, prefix)
	}
	if tenant == "" || strings.Contains(tenant, ".") {
		return "", fmt.Errorf("topic %q is not a single-tenant ingest topic", topic)
	}
	return tenant, nil
}

// Parse unmarshals a CloudEvents JSON payload.
func Parse(body []byte) (cloudevents.Event, error) {
	event := cloudevents.NewEvent()
	if err := json.Unmarshal(body, &event); err != nil {
		return cloudevents.Event{}, fmt.Errorf("unmarshal cloud event: %w", err)
	}
	return event, nil
}

// Validate checks CE fields against the design Validation (Kafka ingest) rules.
func Validate(topicPrefix, topic string, body []byte, grants GrantChecker) (*Accepted, error) {
	if !TopicMatches(topicPrefix, topic) {
		return nil, fmt.Errorf("topic %q is not an ingest topic", topic)
	}
	topicTenant, err := TenantFromTopic(topicPrefix, topic)
	if err != nil {
		return nil, err
	}
	if bytes.IndexByte(body, 0) >= 0 {
		return nil, fmt.Errorf("payload contains NUL byte")
	}

	event, err := Parse(body)
	if err != nil {
		return nil, err
	}
	if event.SpecVersion() != "1.0" {
		return nil, fmt.Errorf("specversion must be 1.0")
	}
	if event.ID() == "" {
		return nil, fmt.Errorf("id is required")
	}
	if len(event.ID()) > MaxIDLen {
		return nil, fmt.Errorf("id exceeds %d bytes", MaxIDLen)
	}
	if event.Source() == "" {
		return nil, fmt.Errorf("source is required")
	}
	if len(event.Source()) > MaxSourceLen {
		return nil, fmt.Errorf("source exceeds %d bytes", MaxSourceLen)
	}
	if event.Type() == "" {
		return nil, fmt.Errorf("type is required")
	}
	if event.Time().IsZero() {
		return nil, fmt.Errorf("time is required")
	}

	tenant, _ := extensionString(event, extTenant)
	if tenant == "" {
		return nil, fmt.Errorf("%s extension is required", extTenant)
	}
	if tenant != topicTenant {
		return nil, fmt.Errorf("%s %q does not match topic tenant %q", extTenant, tenant, topicTenant)
	}

	kind, _ := extensionString(event, extKind)
	if kind == "" {
		return nil, fmt.Errorf("%s extension is required", extKind)
	}

	severity, _ := extensionString(event, extSeverity)
	switch severity {
	case "info", "warning", "critical":
	default:
		return nil, fmt.Errorf("severity must be info, warning, or critical")
	}

	matches := typePattern.FindStringSubmatch(event.Type())
	if matches == nil {
		return nil, fmt.Errorf("type must match osac.notification.<kind>.<name>")
	}
	if matches[1] != kind {
		return nil, fmt.Errorf("type kind segment %q must equal kind %q", matches[1], kind)
	}

	if err := grants.Check(event.Source(), kind); err != nil {
		return nil, err
	}

	var data Data
	if len(event.Data()) > 0 {
		if err := json.Unmarshal(event.Data(), &data); err != nil {
			return nil, fmt.Errorf("unmarshal data: %w", err)
		}
	}
	if data.Title == "" {
		return nil, fmt.Errorf("data.title is required")
	}

	matchSubs := true
	if raw, ok := event.Extensions()[extMatchSubscriptions]; ok {
		switch v := raw.(type) {
		case bool:
			matchSubs = v
		case string:
			matchSubs = v == "true" || v == "1"
		default:
			matchSubs = false
		}
	}

	// An announcement resolves its recipients from its scope at fan-out time
	// and reaches users only through their copies: it carries an envelope
	// naming its master, no recipients of its own, and never matches webhook
	// subscriptions.
	if kind == KindAnnouncement {
		if data.Announcement == nil || data.Announcement.MasterID == "" {
			return nil, fmt.Errorf("data.announcement.master_id is required for announcements")
		}
		if data.Announcement.Scope != ScopeTenant && data.Announcement.Scope != ScopePlatform {
			return nil, fmt.Errorf("data.announcement.scope must be %q or %q", ScopeTenant, ScopePlatform)
		}
		if len(data.Recipients) > 0 {
			return nil, fmt.Errorf("data.recipients must be empty for announcements; the scope resolves them")
		}
		if matchSubs {
			return nil, fmt.Errorf("%s must be false for announcements", extMatchSubscriptions)
		}
	} else if data.Announcement != nil {
		return nil, fmt.Errorf("data.announcement is only valid when the kind is %q", KindAnnouncement)
	}

	// A recipient-less event is valid only when subscription matching can
	// still produce deliveries. With matching disabled it would produce
	// neither inbox rows nor deliveries, so reject it. Announcements are
	// exempt: the grant rule resolves their recipients downstream.
	if kind != KindAnnouncement && len(UserRecipientIDs(data.Recipients)) == 0 && !matchSubs {
		return nil, fmt.Errorf("data.recipients must include at least one recipient when subscription matching is disabled")
	}

	return &Accepted{
		Event:     event,
		Tenant:    tenant,
		Source:    event.Source(),
		ID:        event.ID(),
		Kind:      kind,
		Type:      event.Type(),
		Severity:  severity,
		Topic:     topic,
		MatchSubs: matchSubs,
		Data:      data,
		Payload:   append(json.RawMessage(nil), body...),
	}, nil
}

// UserRecipientIDs returns ids for recipients with type user (case-insensitive).
func UserRecipientIDs(recipients []Recipient) []string {
	ids := make([]string, 0, len(recipients))
	seen := map[string]struct{}{}
	for _, r := range recipients {
		if !strings.EqualFold(r.Type, "user") {
			continue
		}
		if r.ID == "" {
			continue
		}
		if _, ok := seen[r.ID]; ok {
			continue
		}
		seen[r.ID] = struct{}{}
		ids = append(ids, r.ID)
	}
	return ids
}

// KindFromSegment maps a CloudEvent kind segment to the Notification kind it
// names. This is the single segment→kind mapping; fan-out, subscription
// matching, and the grant map all share it.
func KindFromSegment(segment string) (privatev1.NotificationKind, error) {
	switch segment {
	case KindEvent:
		return privatev1.NotificationKind_NOTIFICATION_KIND_EVENT, nil
	case KindQuota:
		return privatev1.NotificationKind_NOTIFICATION_KIND_QUOTA, nil
	case KindBilling:
		return privatev1.NotificationKind_NOTIFICATION_KIND_BILLING, nil
	case KindAnnouncement:
		return privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT, nil
	default:
		return 0, fmt.Errorf("unsupported kind %q", segment)
	}
}

func extensionString(event cloudevents.Event, name string) (string, bool) {
	raw, ok := event.Extensions()[name]
	if !ok || raw == nil {
		return "", false
	}
	switch v := raw.(type) {
	case string:
		return v, true
	default:
		return fmt.Sprint(v), true
	}
}
