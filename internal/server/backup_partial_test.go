package server

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/backup"
	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/internal/media"
)

type partialBackupStore struct {
	*covnotesBackupStore
	failEndpoint string
}

func (s *partialBackupStore) Put(ctx context.Context, ep media.EndpointConfig, key string, src io.Reader, size int64) (string, error) {
	if ep.ID == s.failEndpoint {
		return "", errors.New("injected endpoint failure")
	}
	return s.covnotesBackupStore.Put(ctx, ep, key, src, size)
}

func TestBackupTaskPreservesPartialUploadKey(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "partial-backup.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	store := &partialBackupStore{covnotesBackupStore: newCovnotesBackupStore(), failEndpoint: "secondary"}
	endpoints := []media.EndpointConfig{
		{ID: "primary", Bucket: "test", Endpoint: "http://localhost:9000", AccessKeyID: "k", SecretAccessKey: "s", Region: "us-east-1", ForcePathStyle: true},
		{ID: "secondary", Bucket: "test", Endpoint: "http://localhost:9001", AccessKeyID: "k", SecretAccessKey: "s", Region: "us-east-1", ForcePathStyle: true},
	}
	s := &Server{db: d, backupService: backup.NewService(d.DB, store, endpoints, []byte("0123456789abcdef0123456789abcdef"))}

	result, err := s.backupTask(context.Background(), &jobs.RunContext{DB: d.DB})
	if err == nil {
		t.Fatal("partial upload returned nil error")
	}
	const prefix = "Backup partially uploaded to "
	if !strings.HasPrefix(result, prefix) {
		t.Fatalf("result = %q, want partial-upload result with object key", result)
	}
	key := strings.TrimPrefix(result, prefix)
	if !strings.HasPrefix(key, "backups/") {
		t.Fatalf("partial result key = %q, want backup object key", key)
	}
	if _, ok := store.objects["primary/"+key]; !ok {
		t.Error("successful primary replica is missing")
	}
	if _, ok := store.objects["secondary/"+key]; ok {
		t.Error("failed secondary replica unexpectedly exists")
	}
}
