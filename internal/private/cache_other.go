//go:build !windows && !linux && !darwin

package private

// No other platform is admitted until its native filesystem and identity checks are implemented.
func openCacheRoot(string) (*CacheRoot, error) { return nil, ErrCacheUnsupported }

func checkCacheBinding(*CacheRoot) error { return ErrCacheUnsupported }
