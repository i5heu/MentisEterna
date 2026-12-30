package media

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

// ListObjects preserves the existing wrapper's list fault injection now that
// unknown-object cleanup consumes object metadata instead of keys alone.
func (w *covmediaStoreWrapper) ListObjects(ctx context.Context, ep EndpointConfig, prefix string) ([]S3ObjectInfo, error) {
	if w.failList[ep.ID] {
		return nil, fmt.Errorf("simulated list failure for %s", ep.ID)
	}
	return w.fakeReplicaStore.ListObjects(ctx, ep, prefix)
}

type cleanupMetadataStore struct {
	*fakeReplicaStore
	lastModified map[string]time.Time
}

func (s *cleanupMetadataStore) ListObjects(ctx context.Context, ep EndpointConfig, prefix string) ([]S3ObjectInfo, error) {
	objects, err := s.fakeReplicaStore.ListObjects(ctx, ep, prefix)
	for i := range objects {
		if modified, ok := s.lastModified[objects[i].Key]; ok {
			objects[i].LastModified = modified
		}
	}
	return objects, err
}

type cleanupOwnershipStore struct {
	*fakeReplicaStore
	afterList func()
}

func (s *cleanupOwnershipStore) ListObjects(ctx context.Context, ep EndpointConfig, prefix string) ([]S3ObjectInfo, error) {
	objects, err := s.fakeReplicaStore.ListObjects(ctx, ep, prefix)
	if s.afterList != nil {
		afterList := s.afterList
		s.afterList = nil
		afterList()
	}
	return objects, err
}

func TestDeleteUnknownS3FilesRechecksOwnershipAfterSnapshot(t *testing.T) {
	store := &cleanupOwnershipStore{fakeReplicaStore: newFakeReplicaStore()}
	svc := covmediaNewServiceWithStore(t, store)
	key := "files/2026/12/29/newly-committed"
	putFakeS3Object(t, store.fakeReplicaStore, "primary", key, []byte("active upload"))

	// Commit ownership after the initial known-key snapshot but before the
	// per-object delete decision. The old snapshot-only check deleted this
	// active object; the fresh query must preserve it.
	store.afterList = func() {
		if _, err := svc.DB.Exec(`INSERT INTO files (
			storage_key, filename, mime_type, size_bytes, ciphertext_sha256, aes_key, aes_nonce
		) VALUES (?, 'new.bin', 'application/octet-stream', 13, 'new', X'00', X'00')`, key); err != nil {
			t.Errorf("commit new ownership: %v", err)
		}
	}
	result, err := svc.DeleteUnknownS3Files(context.Background())
	if err != nil {
		t.Fatalf("DeleteUnknownS3Files: %v", err)
	}
	if result.Deleted != 0 {
		t.Fatalf("Deleted = %d, want 0 for newly committed ownership", result.Deleted)
	}
	store.mu.Lock()
	_, exists := store.objects["primary/"+key]
	store.mu.Unlock()
	if !exists {
		t.Fatal("newly committed active object was deleted")
	}
}

func TestDeleteUnknownS3FilesOwnershipRecheckFailurePreservesObject(t *testing.T) {
	store := &cleanupOwnershipStore{fakeReplicaStore: newFakeReplicaStore()}
	svc := covmediaNewServiceWithStore(t, store)
	key := "files/2026/12/29/lookup-failure"
	putFakeS3Object(t, store.fakeReplicaStore, "primary", key, []byte("unknown ownership"))

	// Remove the ownership table only after the initial snapshot. A transient
	// recheck failure must be reported and must never authorize deletion.
	store.afterList = func() {
		if _, err := svc.DB.Exec(`DROP TABLE files`); err != nil {
			t.Errorf("inject ownership lookup failure: %v", err)
		}
	}
	result, err := svc.DeleteUnknownS3Files(context.Background())
	if err != nil {
		t.Fatalf("DeleteUnknownS3Files endpoint error contract changed: %v", err)
	}
	if len(result.Errors) == 0 || !strings.Contains(strings.Join(result.Errors, ";"), "recheck ownership") {
		t.Fatalf("Errors = %v, want ownership recheck failure", result.Errors)
	}
	if result.Deleted != 0 {
		t.Fatalf("Deleted = %d, want 0 after ownership lookup failure", result.Deleted)
	}
	store.mu.Lock()
	_, exists := store.objects["primary/"+key]
	store.mu.Unlock()
	if !exists {
		t.Fatal("object with unknown ownership was deleted")
	}
}

func TestDeleteUnknownS3FilesLastModifiedGrace(t *testing.T) {
	now := time.Now().UTC()
	cases := map[string]struct {
		lastModified time.Time
		wantDeleted  int
		wantPresent  bool
	}{
		// A recent object may belong to an upload whose DB commit is still in
		// flight, so it must survive the conservative grace period.
		"recent object": {lastModified: now.Add(-time.Hour), wantPresent: true},
		// An object older than the grace period and still unknown at the fresh
		// ownership check remains eligible for permanent cleanup.
		"old unknown object": {lastModified: now.Add(-unknownS3DeleteGracePeriod - time.Hour), wantDeleted: 1},
		// Future timestamps can result from clock skew; failing closed avoids
		// turning skew into immediate deletion of a new upload.
		"future timestamp": {lastModified: now.Add(time.Hour), wantPresent: true},
		// Legacy stores without metadata retain delete-after-recheck behavior;
		// this case documents that they receive no age-based grace.
		"missing timestamp": {lastModified: time.Time{}, wantDeleted: 1},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			store := &cleanupMetadataStore{
				fakeReplicaStore: newFakeReplicaStore(),
				lastModified:     map[string]time.Time{},
			}
			svc := covmediaNewServiceWithStore(t, store)
			key := "files/2026/12/29/grace"
			store.lastModified[key] = tc.lastModified
			putFakeS3Object(t, store.fakeReplicaStore, "primary", key, []byte("payload"))

			result, err := svc.DeleteUnknownS3Files(context.Background())
			if err != nil {
				t.Fatalf("DeleteUnknownS3Files: %v", err)
			}
			if result.Deleted != tc.wantDeleted {
				t.Fatalf("Deleted = %d, want %d (errors %v)", result.Deleted, tc.wantDeleted, result.Errors)
			}
			store.mu.Lock()
			_, exists := store.objects["primary/"+key]
			store.mu.Unlock()
			if exists != tc.wantPresent {
				t.Fatalf("object present = %v, want %v", exists, tc.wantPresent)
			}
		})
	}
}

func TestS3ListObjectsParsesLastModified(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = fmt.Fprint(w, `<ListBucketResult><IsTruncated>false</IsTruncated>`+
			`<Contents><Key>files/a</Key><Size>10</Size><LastModified>2026-12-29T20:00:00.123456789Z</LastModified></Contents>`+
			`<Contents><Key>files/b</Key><Size>20</Size><LastModified>2026-12-29T20:00:00Z</LastModified></Contents>`+
			`</ListBucketResult>`)
	}))
	defer server.Close()

	store := NewS3Store()
	store.SetClient(server.Client())
	got, err := store.ListObjects(context.Background(), covmediaS3EP(server), "files/")
	if err != nil {
		t.Fatalf("ListObjects: %v", err)
	}
	want := []S3ObjectInfo{
		{Key: "files/a", Size: 10, LastModified: time.Date(2026, 12, 29, 20, 0, 0, 123456789, time.UTC)},
		{Key: "files/b", Size: 20, LastModified: time.Date(2026, 12, 29, 20, 0, 0, 0, time.UTC)},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("ListObjects mismatch (-want +got):\n%s", diff)
	}
}

func TestS3ListObjectsRejectsMalformedLastModified(t *testing.T) {
	cases := map[string]string{
		// Invalid metadata must not be interpreted as a zero timestamp and
		// then used as evidence that an object is old enough to delete.
		"not a timestamp": "yesterday",
		// S3 timestamps are RFC3339; a space-separated local time is ambiguous.
		"ambiguous local timestamp": "2026-12-29 20:00:00",
	}
	for name, value := range cases {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = fmt.Fprintf(w, `<ListBucketResult><Contents><Key>files/bad</Key><LastModified>%s</LastModified></Contents></ListBucketResult>`, value)
			}))
			defer server.Close()
			store := NewS3Store()
			store.SetClient(server.Client())
			_, err := store.ListObjects(context.Background(), covmediaS3EP(server), "files/")
			var parseErr *time.ParseError
			if !errors.As(err, &parseErr) {
				t.Fatalf("error = %v, want wrapped *time.ParseError", err)
			}
			if !strings.Contains(err.Error(), "files/bad") {
				t.Fatalf("error = %v, want object key", err)
			}
		})
	}
}
