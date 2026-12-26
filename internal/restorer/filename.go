package restorer

import (
	"os"
	"path/filepath"

	"github.com/restic/restic/internal/errors"
)

// entriesToKeep returns the directory entries that restore --delete must leave
// in place. An entry is kept when it exactly matches a snapshot name. It is
// also kept when a snapshot name is absent from the listing, Lstat of that
// name succeeds, and os.SameFile reports that the entry is that same file.
// The listing check keeps a second hard link from being treated as the same
// spelling: if the snapshot name is present, another name for the same inode
// is a different entry and is not kept.
func entriesToKeep(dir string, entries, expectedFilenames []string) (map[string]struct{}, error) {
	listed := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		listed[entry] = struct{}{}
	}

	expected := make(map[string]struct{}, len(expectedFilenames))
	for _, name := range expectedFilenames {
		expected[name] = struct{}{}
	}

	keep := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if _, ok := expected[entry]; ok {
			keep[entry] = struct{}{}
		}
	}

	type listedFile struct {
		name string
		info os.FileInfo
	}
	var candidates []listedFile
	loaded := false
	loadCandidates := func() error {
		if loaded {
			return nil
		}
		for _, entry := range entries {
			if _, ok := keep[entry]; ok {
				continue
			}
			info, err := os.Lstat(filepath.Join(dir, entry))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			candidates = append(candidates, listedFile{name: entry, info: info})
		}
		loaded = true
		return nil
	}

	for _, name := range expectedFilenames {
		if _, ok := listed[name]; ok {
			continue
		}

		info, err := os.Lstat(filepath.Join(dir, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if err := loadCandidates(); err != nil {
			return nil, err
		}
		for _, candidate := range candidates {
			if _, ok := keep[candidate.name]; ok {
				continue
			}
			if os.SameFile(info, candidate.info) {
				keep[candidate.name] = struct{}{}
			}
		}
	}

	return keep, nil
}
