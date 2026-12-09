package postgresx_test

import (
	"testing"

	"github.com/githubnext/gh-cao/server/internal/postgresx"
	"github.com/githubnext/gh-cao/server/internal/testutil"
)

// Metric callbacks poll publication state on every collection, so an
// unopened store must fail rather than panic the SDK reader.
func TestPublicationStateRejectsUnopenedStore(t *testing.T) {
	if _, err := (&postgresx.Store{}).PublicationState(t.Context()); err == nil {
		t.Fatal("unopened store returned publication state")
	}
}

func TestPublicationStateMatchesStateHeaderWithoutCounts(t *testing.T) {
	store := testutil.Postgres(t, t.Context(), "CAO_TEST_POSTGRES_URL")
	empty, err := store.PublicationState(t.Context())
	if err != nil || empty.Ready || empty.Revision != 0 {
		t.Fatalf("empty publication state = %+v, %v", empty, err)
	}
	acquisition := store.Acquisition()
	identity := acquisitionIdentity()
	if err := acquisition.SetEnrollment(t.Context(), identity.Repository, identity.InstallationID); err != nil {
		t.Fatal(err)
	}
	if changed, err := acquisition.Activate(t.Context(), publishNative(t, acquisition, acquisitionEvidence(identity))); err != nil || !changed {
		t.Fatalf("activate: %t %v", changed, err)
	}
	full, err := store.State(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	header, err := store.PublicationState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !header.Ready || header.Revision != full.Revision || header.DataRevision != full.DataRevision || !header.EvaluatedAt.Equal(full.EvaluatedAt) {
		t.Fatalf("header %+v does not match state %+v", header, full)
	}
	if len(header.Counts) != 0 {
		t.Fatal("publication header counted canonical rows")
	}
}
