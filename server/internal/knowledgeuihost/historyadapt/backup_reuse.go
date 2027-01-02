package historyadapt

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// A restart may reuse a recent recovery point, but cannot extend its lifetime.
const historyBackupReuseWindow = 6 * time.Hour

// ensureKBBackup runs under the import lease. Reuse reads only the compressed
// recovery point, avoiding another data walk and compression of the live KB.
func ensureKBBackup(data string, now time.Time) (string, error) {
	dir := historyBackupDir(data)
	entries, _ := os.ReadDir(dir)
	type candidate struct {
		name string
		at   time.Time
		n    int
	}
	var candidates []candidate
	for _, entry := range entries {
		m := historyBackupName.FindStringSubmatch(entry.Name())
		if m == nil || !entry.Type().IsRegular() {
			continue
		}
		at, err := time.Parse("20060102150405", m[1])
		if err != nil {
			continue
		}
		n, _ := strconv.Atoi(m[2])
		candidates = append(candidates, candidate{entry.Name(), at, n})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].at.Equal(candidates[j].at) {
			return candidates[i].at.After(candidates[j].at)
		}
		return candidates[i].n > candidates[j].n
	})
	// Only reuse a recovery point retention will keep. Do not prune any old
	// recovery points until a reusable or newly written archive is verified.
	for _, candidate := range candidates[:min(historyBackupsKept, len(candidates))] {
		if candidate.at.After(now) || now.Sub(candidate.at) > historyBackupReuseWindow {
			continue
		}
		file := filepath.Join(dir, candidate.name)
		if !validKBBackup(file, filepath.Base(filepath.Clean(data))) {
			continue
		}
		if _, err := pruneKBBackups(dir, historyBackupsKept); err != nil {
			return "", err
		}
		return file, nil
	}
	return backupKB(data, now)
}

func validKBBackup(file, base string) bool {
	f, err := os.Open(file)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return false
	}
	gz, err := gzip.NewReader(f)
	if err != nil {
		return false
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	nonempty := false
	for {
		h, err := tr.Next()
		if err == io.EOF {
			// tar EOF alone does not verify gzip's checksum and length trailer.
			_, err = io.Copy(io.Discard, gz)
			return nonempty && err == nil
		}
		if err != nil || !strings.HasPrefix(h.Name, base+"/") || path.Clean(h.Name) != strings.TrimSuffix(h.Name, "/") {
			return false
		}
		if h.Typeflag == tar.TypeReg && h.Size > 0 {
			nonempty = true
		}
		if _, err := io.Copy(io.Discard, tr); err != nil {
			return false
		}
	}
}
