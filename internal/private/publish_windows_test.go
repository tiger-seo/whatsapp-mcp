package private

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestPublishRefusesSharedTarget(t *testing.T) {
	dir := privateTemp(t)
	path := filepath.Join(dir, "secret")
	if err := PublishNew(dir, "secret", []byte("kept\n")); err != nil {
		t.Fatal(err)
	}
	grantUsers(t, path, "R")
	var pe *Error
	if err := PublishReplace(dir, "secret", []byte("lost\n")); !errors.As(err, &pe) {
		t.Errorf("error = %v, want an *Error", err)
	}
	wantContent(t, path, "kept\n")
	wantNames(t, dir, "secret")
}
