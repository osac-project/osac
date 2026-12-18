package servers

import (
	"testing"

	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func subscriptionSpecWithGroups(org string, groups ...string) *publicv1.SubscriptionSpec {
	return publicv1.SubscriptionSpec_builder{
		Organization: publicv1.SubscriptionOrganization_builder{Id: org}.Build(),
		Owner:        publicv1.SubscriptionOwner_builder{Groups: groups}.Build(),
	}.Build()
}

func TestQualifiedSubscriptionGroups(t *testing.T) {
	tests := []struct {
		name    string
		spec    *publicv1.SubscriptionSpec
		want    []string
		wantErr codes.Code
	}{
		{
			name: "bare tenant group is qualified with the org",
			spec: subscriptionSpecWithGroups("org-uuid", "developers"),
			want: []string{"org-uuid/developers"},
		},
		{
			name: "org-prefixed group of the same org is kept",
			spec: subscriptionSpecWithGroups("org-uuid", "org-uuid/developers"),
			want: []string{"org-uuid/developers"},
		},
		{
			name: "duplicate groups collapse",
			spec: subscriptionSpecWithGroups("org-uuid", "developers", "developers"),
			want: []string{"org-uuid/developers"},
		},
		{
			name:    "group of another org is rejected",
			spec:    subscriptionSpecWithGroups("org-uuid", "other-org/developers"),
			wantErr: codes.InvalidArgument,
		},
		{
			name: "allowlisted OpenShift OAuth groups stay bare",
			spec: subscriptionSpecWithGroups("org-uuid", "system:cluster-admins", "system:masters", "developers"),
			want: []string{"system:cluster-admins", "system:masters", "org-uuid/developers"},
		},
		{
			name:    "unknown system groups are rejected",
			spec:    subscriptionSpecWithGroups("org-uuid", "system:oauth"),
			wantErr: codes.InvalidArgument,
		},
		{
			name:    "empty group name is rejected",
			spec:    subscriptionSpecWithGroups("org-uuid", ""),
			wantErr: codes.InvalidArgument,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := qualifiedSubscriptionGroups(tt.spec)
			if tt.wantErr != codes.OK {
				if status.Code(err) != tt.wantErr {
					t.Fatalf("qualifiedSubscriptionGroups() error = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("qualifiedSubscriptionGroups(): %v", err)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("qualified groups = %v, want %v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Fatalf("qualified groups = %v, want %v", got, tt.want)
				}
			}
		})
	}
}
