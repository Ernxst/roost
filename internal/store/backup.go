package store

import (
	"database/sql"
	"errors"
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

// A Backup is one attempt to back the library up to a folder.
type Backup struct {
	Dir        string    `json:"dir"`
	FinishedAt time.Time `json:"finishedAt"`
	// Error says why the backup failed; it is empty when the copy was made.
	Error string `json:"error"`
}

func (s *Store) RecordBackup(b Backup) error {
	_, err := s.db.Exec(`INSERT INTO backups (dir, finished_at, error) VALUES (?, ?, ?)`,
		b.Dir, b.FinishedAt.UnixMilli(), b.Error)
	return err
}

// LastBackup is the last backup to the folder in Settings, or nil when
// backups are off or none has run there.
func (s *Store) LastBackup() (*Backup, error) {
	settings, err := s.Settings()
	if err != nil || settings.BackupDir == "" {
		return nil, err
	}
	b := Backup{Dir: settings.BackupDir}
	var finished int64
	err = s.db.QueryRow(`SELECT finished_at, error FROM backups WHERE dir = ? ORDER BY id DESC LIMIT 1`,
		b.Dir).Scan(&finished, &b.Error)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	b.FinishedAt = time.UnixMilli(finished)
	return &b, err
}
