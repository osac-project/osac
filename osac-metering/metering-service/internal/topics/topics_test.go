/*
Copyright (c) 2026 Red Hat, Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in
compliance with the License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package topics

import (
	"testing"

	"github.com/osac-project/osac-metering/schema"
)

// TestTopicPrefixResolution checks the default-prefix convenience against the prefix-aware
// form: an empty prefix must name exactly the topics the shared constants name, and a
// configured prefix must be kept.
func TestTopicPrefixResolution(t *testing.T) {
	if got := EventTopic("", "acme"); got != Events("acme") || got != "osac.events.acme" {
		t.Fatalf("empty prefix must use the default, got %q", got)
	}

	// With the environment unset, the heartbeat and dead-letter prefixes fall back to the
	// shared constants, so the convenience names the same topics as the schema module.
	if HeartbeatPrefix != schema.HeartbeatPrefix || DeadLetterPrefix != schema.DeadLetterPrefix {
		t.Fatalf("unset prefixes must be the shared constants, got %q and %q",
			HeartbeatPrefix, DeadLetterPrefix)
	}
	if got := Heartbeat("acme"); got != "osac.metering.heartbeat.acme" {
		t.Fatalf("unset prefix must use the default, got %q", got)
	}
	if got := DeadLetter("acme"); got != "osac.metering.dlq.acme" {
		t.Fatalf("unset prefix must use the default, got %q", got)
	}
	if got := EventTopic("pr2100v1.events.", "acme"); got != "pr2100v1.events.acme" {
		t.Fatalf("configured prefix must be kept, got %q", got)
	}

	// A deployment that shares its Kafka cluster with others configures its heartbeat and
	// dead-letter prefixes through the environment; the adapters read the same variables.
	// The environment is read once at package init, so the configured values are set on
	// the package variables directly and restored when the test ends.
	heartbeat, deadLetter := HeartbeatPrefix, DeadLetterPrefix
	HeartbeatPrefix, DeadLetterPrefix = "pr2100v1.metering.heartbeat.", "pr2100v1.metering.dlq."
	t.Cleanup(func() { HeartbeatPrefix, DeadLetterPrefix = heartbeat, deadLetter })

	if got := Heartbeat("acme"); got != "pr2100v1.metering.heartbeat.acme" {
		t.Fatalf("configured prefix must be kept, got %q", got)
	}
	if got := DeadLetter("acme"); got != "pr2100v1.metering.dlq.acme" {
		t.Fatalf("configured prefix must be kept, got %q", got)
	}
}
