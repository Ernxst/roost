package store

import (
	"os"
	"path/filepath"
	"slices"
	"time"
)

// keepBackups is how many daily copies of the library a backup folder holds.
const keepBackups = 14

// backupPattern matches the copies Backup writes, one per day.
const backupPattern = "library-????-??-??.db"

// Backup writes a copy of the library, without its media, to dir as that
// day's library-YYYY-MM-DD.db, replacing an earlier copy from the same day.
func (s *Store) Backup(dir string, now time.Time) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "library-"+now.Format("2006-01-02")+".db")
	tmp := path + ".partial"
	os.Remove(tmp)
	if _, err := s.db.Exec(`VACUUM INTO ?`, tmp); err != nil {
		os.Remove(tmp)
		return "", err
	}
	return path, os.Rename(tmp, path)
}

// PruneBackups deletes all but the newest keepBackups copies in dir.
func PruneBackups(dir string) error {
	paths, err := filepath.Glob(filepath.Join(dir, backupPattern))
	if err != nil {
		return err
	}
	slices.Sort(paths)
	for len(paths) > keepBackups {
		if err := os.Remove(paths[0]); err != nil {
			return err
		}
		paths = paths[1:]
	}
	return nil
}
