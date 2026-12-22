package authgate

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	authv1 "k8s.io/api/authentication/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
)

// GroupResource is the OpenShift group membership API.
var GroupResource = schema.GroupVersionResource{Group: "user.openshift.io", Version: "v1", Resource: "groups"}

// OpenShiftAuthenticator validates an OpenShift OAuth token with a
// TokenReview, then checks membership of an existing group. OSAC never creates
// the group.
type OpenShiftAuthenticator struct {
	Client  kubernetes.Interface
	Dynamic dynamic.Interface
	Group   string
}

// Authenticate returns nil for a member of the configured group, ErrForbidden
// for an authenticated non-member, and ErrUnauthenticated for a token the API
// server does not accept.
func (a *OpenShiftAuthenticator) Authenticate(ctx context.Context, token string) error {
	if a.Group == "" {
		return errors.New("OPENSHIFT_GROUP is required")
	}
	review, err := a.Client.AuthenticationV1().TokenReviews().Create(ctx,
		&authv1.TokenReview{Spec: authv1.TokenReviewSpec{Token: token}},
		metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("token review: %w", err)
	}
	if !review.Status.Authenticated {
		return ErrUnauthenticated
	}
	username := review.Status.User.Username
	// The API server may already resolve OpenShift group membership into the
	// TokenReview response; trust that before a second API call.
	if contains(review.Status.User.Groups, a.Group) {
		return nil
	}
	group, err := a.Dynamic.Resource(GroupResource).Get(ctx, a.Group, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return ErrForbidden
	}
	if err != nil {
		return fmt.Errorf("read group %s: %w", a.Group, err)
	}
	users, _, err := unstructured.NestedStringSlice(group.Object, "users")
	if err != nil {
		return fmt.Errorf("read group %s users: %w", a.Group, err)
	}
	if groupUserMatches(users, username) {
		return nil
	}
	return ErrForbidden
}

// groupUserMatches reports whether username is listed in a Group's users.
// OpenShift's Group API rejects a raw username containing ":", so such names
// (including every service account's system:serviceaccount:<ns>:<name>) are
// stored as b64:<base64>. An entry that cannot be decoded is never a match.
func groupUserMatches(users []string, username string) bool {
	for _, user := range users {
		if user == username {
			return true
		}
		if decoded, ok := decodeB64GroupUser(user); ok && decoded == username {
			return true
		}
	}
	return false
}

func decodeB64GroupUser(user string) (string, bool) {
	const prefix = "b64:"
	if !strings.HasPrefix(user, prefix) {
		return "", false
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(user, prefix))
	if err != nil {
		return "", false
	}
	return string(decoded), true
}
