package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDeleteUnknownS3FilesHandlerHonorsRequestCancellation(t *testing.T) {
	s := newTestServer(t)
	store := covinfraAttachMedia(t, s)
	store.objects["primary/files/canceled-cleanup"] = []byte("must survive")

	req := httptest.NewRequest(http.MethodPost, "/maintenance/delete-unknown-s3-files", nil)
	ctx, cancel := context.WithCancel(req.Context())
	cancel()
	req = req.WithContext(ctx)
	w := httptest.NewRecorder()
	s.handleDeleteUnknownS3Files(w, req)

	// A detached background context would delete the planted orphan and
	// return 200. Request cancellation must stop the initial DB work instead.
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 (body %s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), context.Canceled.Error()) {
		t.Fatalf("body = %s, want context cancellation", w.Body.String())
	}
	if _, exists := store.objects["primary/files/canceled-cleanup"]; !exists {
		t.Fatal("canceled cleanup deleted an object")
	}
}
