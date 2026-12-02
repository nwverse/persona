// Package filehash computes streaming cryptographic digests for files on disk.
//
//persona:layer library
package filehash

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
)

// SHA256 returns the lowercase hex SHA-256 digest of the file at path.
func SHA256(path string) (string, error) {
	sum, _, err := SHA256Size(path)
	return sum, err
}

// SHA256Size streams path to compute its lowercase hex SHA-256 digest and byte count.
func SHA256Size(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}
