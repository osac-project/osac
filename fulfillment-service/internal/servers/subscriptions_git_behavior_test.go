package servers

import (
	"testing"

	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
)

func TestSubscriptionUpdateMaskAndMerge(t *testing.T) {
	stored := publicv1.Subscription_builder{
		Id: "tenant-a-access",
		Metadata: publicv1.Metadata_builder{
			Name: "tenant-a-access", Labels: map[string]string{"keep": "yes"}, Annotations: map[string]string{"old": "value"},
		}.Build(),
		Spec: publicv1.SubscriptionSpec_builder{
			Organization: publicv1.SubscriptionOrganization_builder{Id: "tenant-a"}.Build(),
			Owner:        publicv1.SubscriptionOwner_builder{Groups: []string{"developers"}}.Build(),
			ModelRefs:    []*publicv1.SubscriptionModelRef{publicv1.SubscriptionModelRef_builder{Name: "granite-3b"}.Build()},
			Priority:     5,
		}.Build(),
	}.Build()
	incoming := publicv1.Subscription_builder{
		Id: "tenant-a-access",
		Metadata: publicv1.Metadata_builder{
			Name: "tenant-a-access", Labels: map[string]string{"replace": "me"}, Annotations: map[string]string{"new": "annotation"},
		}.Build(),
		Spec: publicv1.SubscriptionSpec_builder{
			Owner:     publicv1.SubscriptionOwner_builder{Users: []string{"user@example.test"}}.Build(),
			ModelRefs: []*publicv1.SubscriptionModelRef{publicv1.SubscriptionModelRef_builder{Name: "llama-8b"}.Build()},
			Priority:  9,
		}.Build(),
	}.Build()

	t.Run("mask selects independent fields and replaces maps", func(t *testing.T) {
		paths, err := subscriptionUpdatePaths(&fieldmaskpb.FieldMask{Paths: []string{
			"metadata.labels", "spec.owner", "spec.priority",
		}}, incoming)
		if err != nil {
			t.Fatalf("subscriptionUpdatePaths: %v", err)
		}
		merged := mergeSubscription(stored, incoming, paths)
		if got := merged.GetMetadata().GetLabels(); len(got) != 1 || got["replace"] != "me" {
			t.Fatalf("labels = %#v, want replacement map", got)
		}
		if got := merged.GetMetadata().GetAnnotations(); len(got) != 1 || got["old"] != "value" {
			t.Fatalf("unmasked annotations changed: %#v", got)
		}
		if got := merged.GetSpec().GetOwner().GetGroups(); len(got) != 0 {
			t.Fatalf("selected owner groups = %v, want cleared", got)
		}
		if got := merged.GetSpec().GetOwner().GetUsers(); len(got) != 1 || got[0] != "user@example.test" {
			t.Fatalf("selected owner users = %v, want incoming owner", got)
		}
		if got := merged.GetSpec().GetPriority(); got != 9 {
			t.Fatalf("priority = %d, want 9", got)
		}
		if got := merged.GetSpec().GetModelRefs()[0].GetName(); got != "granite-3b" {
			t.Fatalf("unmasked model refs = %q, want granite-3b", got)
		}
	})

	t.Run("maskless update chooses present writable fields", func(t *testing.T) {
		paths, err := subscriptionUpdatePaths(nil, incoming)
		if err != nil {
			t.Fatalf("subscriptionUpdatePaths: %v", err)
		}
		if !paths.labels || !paths.annotations || !paths.wholeSpec {
			t.Fatalf("maskless paths = %#v, want maps and whole spec", paths)
		}
		merged := mergeSubscription(stored, incoming, paths)
		if got := merged.GetSpec().GetModelRefs()[0].GetName(); got != "llama-8b" {
			t.Fatalf("model refs = %q, want llama-8b", got)
		}
		if got := merged.GetSpec().GetPriority(); got != 9 {
			t.Fatalf("priority = %d, want 9", got)
		}
	})

	t.Run("rejects unsupported nested owner path", func(t *testing.T) {
		_, err := subscriptionUpdatePaths(&fieldmaskpb.FieldMask{Paths: []string{"spec.owner.users"}}, incoming)
		if err == nil {
			t.Fatal("subscriptionUpdatePaths accepted unsupported nested owner path")
		}
	})

	t.Run("rejects dotted metadata map path", func(t *testing.T) {
		for _, path := range []string{"metadata.labels.team", "metadata.annotations.team"} {
			if _, err := subscriptionUpdatePaths(&fieldmaskpb.FieldMask{Paths: []string{path}}, incoming); err == nil {
				t.Errorf("subscriptionUpdatePaths accepted %q", path)
			}
		}
	})
}

func TestParseSubscriptionDocRoundTripsGeneratedObjects(t *testing.T) {
	subscription := publicTestSubscription("tenant-a-access")
	subscription.GetMetadata().SetAnnotations(map[string]string{"custom": "kept"})
	data, err := renderSubscriptionDoc(subscription, defaultSubscriptionNamespace, 7)
	if err != nil {
		t.Fatalf("renderSubscriptionDoc: %v", err)
	}
	doc, err := parseSubscriptionDoc(subscription.GetId(), data)
	if err != nil {
		t.Fatalf("parseSubscriptionDoc: %v", err)
	}
	if doc.object.GetMetadata().GetVersion() != 7 {
		t.Fatalf("parsed version = %d, want 7", doc.object.GetMetadata().GetVersion())
	}
	if _, ok := doc.object.GetMetadata().GetAnnotations()[subscriptionVersionAnnotation]; ok {
		t.Fatal("internal version annotation leaked from parsed object")
	}
	if got := doc.object.GetMetadata().GetAnnotations()["custom"]; got != "kept" {
		t.Fatalf("custom annotation = %q, want kept", got)
	}
	if got := doc.object.GetSpec().GetOwner().GetGroups(); len(got) != 1 || got[0] != "developers" {
		t.Fatalf("parsed owner groups = %v, want unqualified developers", got)
	}
	if got := doc.object.GetSpec().GetModelRefs()[0].GetNamespace(); got != defaultSubscriptionNamespace {
		t.Fatalf("parsed model namespace = %q, want %q", got, defaultSubscriptionNamespace)
	}
	if doc.policy == nil || doc.policy.GetId() != subscriptionPolicyName(subscription.GetId()) {
		t.Fatalf("parsed AuthPolicy = %v", doc.policy)
	}
}

func TestTokenWindowSeconds(t *testing.T) {
	tests := []struct {
		window string
		want   int64
		ok     bool
	}{
		{window: "1s", want: 1, ok: true},
		{window: "15m", want: 900, ok: true},
		{window: "2h", want: 7200, ok: true},
		{window: "0s"},
		{window: "1d"},
		{window: " 1m"},
	}
	for _, tt := range tests {
		t.Run(tt.window, func(t *testing.T) {
			got, ok := tokenWindowSeconds(tt.window)
			if got != tt.want || ok != tt.ok {
				t.Fatalf("tokenWindowSeconds(%q) = (%d, %t), want (%d, %t)", tt.window, got, ok, tt.want, tt.ok)
			}
		})
	}
}
