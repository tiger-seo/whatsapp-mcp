//go:build !windows && !linux && !darwin

package private

import (
	"errors"
	"os"
)

// Publishing needs a rename that cannot replace another file, which only the three systems above have here.
func openPublishDir(string) (*os.File, error) { return nil, unsupportedRename(errors.ErrUnsupported) }

func createTemporary(*os.File, string, string) (*os.File, error) { return nil, errors.ErrUnsupported }

func renameTemporary(_, _ *os.File, _, _ string, _ bool) error { return errors.ErrUnsupported }

func discardTemporary(_, _ *os.File, _ string) error { return errors.ErrUnsupported }
