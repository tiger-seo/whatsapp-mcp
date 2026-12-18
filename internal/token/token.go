// Package token owns the file that holds the bearer token of the local HTTP service. No error it returns
// contains a token or any other part of the file.
package token

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/tiger-seo/whatsapp-mcp/internal/private"
)

// FileName is the token file in the data directory.
const FileName = "http-token"

const (
	prefix      = "wamcp_"
	secretBytes = 32
	maxFileSize = 128
)

// ErrInvalid reports a private token file that does not hold a token.
var ErrInvalid = errors.New("does not hold a valid token; run `whatsapp-mcp token --new` while `serve` is stopped")

var errChanged = errors.New("was replaced while it was being read; try again")

var encoding = base64.RawURLEncoding

// Path is where the token of a data directory is kept.
func Path(dataDir string) string { return filepath.Join(dataDir, FileName) }

// Load reads the token. An absent token is an error that matches fs.ErrNotExist. A file that is not private
// is refused with the command that fixes it, and nothing is changed.
func Load(dataDir string) (string, error) {
	value, err := load(dataDir)
	if err != nil {
		return "", named(dataDir, err)
	}
	return value, nil
}

func load(dataDir string) (string, error) {
	if err := private.CheckDir(dataDir); err != nil {
		return "", err
	}
	path := Path(dataDir)
	checked, err := private.CheckFile(path)
	if err != nil {
		return "", err
	}
	f, err := private.OpenFile(path, os.O_RDONLY)
	if err != nil {
		return "", err
	}
	defer f.Close()
	// The stricter rules were checked by name, so the open file must be the one that passed them.
	if opened, err := private.FileIDOf(f); err != nil {
		return "", err
	} else if opened != checked {
		return "", errChanged
	}
	data, err := io.ReadAll(io.LimitReader(f, maxFileSize+1))
	if err != nil {
		return "", err
	}
	return parse(data)
}

// parse accepts exactly what Create writes: the value and one newline.
func parse(data []byte) (string, error) {
	value, ok := strings.CutSuffix(string(data), "\n")
	if !ok {
		return "", ErrInvalid
	}
	secret, ok := strings.CutPrefix(value, prefix)
	if !ok {
		return "", ErrInvalid
	}
	raw, err := encoding.DecodeString(secret)
	// Encoding again refuses what the decoder skips or tolerates: line breaks and unused trailing bits.
	if err != nil || len(raw) != secretBytes || encoding.EncodeToString(raw) != secret {
		return "", ErrInvalid
	}
	return value, nil
}

func generate() string {
	var secret [secretBytes]byte
	// Read never fails; it ends the process if the system has no randomness.
	_, _ = rand.Read(secret[:])
	return prefix + encoding.EncodeToString(secret[:])
}

// Create writes a new token where there is none. An existing entry is never replaced: the error matches
// fs.ErrExist. The caller holds the data directory lock.
func Create(dataDir string) (string, error) {
	return write(dataDir, private.PublishNew)
}

// Replace writes a new token over a private regular file, whatever it holds, or where there is none. A link,
// a file with a second name and a file that is not private are refused and left as they are. The caller holds
// the data directory lock.
func Replace(dataDir string) (string, error) {
	return write(dataDir, private.PublishReplace)
}

func write(dataDir string, publish func(dir, name string, data []byte) error) (string, error) {
	value := generate()
	if err := publish(dataDir, FileName, []byte(value+"\n")); err != nil {
		return "", named(dataDir, err)
	}
	return value, nil
}

// RemoveLeftovers removes temporary token files that a stopped process left, and says how many. Only private
// regular files are removed. The caller holds the data directory lock, so no writer is using one.
func RemoveLeftovers(dataDir string) (int, error) {
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("list %s: %w", dataDir, err)
	}
	removed := 0
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), FileName+private.TemporaryInfix) {
			continue
		}
		path := filepath.Join(dataDir, entry.Name())
		if _, err := private.CheckFile(path); err != nil {
			continue
		}
		if err := os.Remove(path); err != nil {
			return removed, fmt.Errorf("remove a leftover token file: %w", err)
		}
		removed++
	}
	return removed, nil
}

func named(dataDir string, err error) error {
	return fmt.Errorf("token file %s: %w", Path(dataDir), err)
}
