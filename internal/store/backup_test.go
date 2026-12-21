package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"roost/internal/xparse"
)

func TestBackupWritesTheDaysCopyOfTheLibrary(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "lib.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Ingest([]xparse.Entry{entry("1", 10, "gopher tunnels", false)}, time.Unix(100, 0)); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "Backups", "roost")

	path, err := s.Backup(dir, time.Date(2026, 12, 21, 19, 30, 0, 0, time.Local))
	if err != nil {
		t.Fatal(err)
	}
	copy, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer copy.Close()
	got, err := copy.Get("1")
	if err != nil {
		t.Fatal(err)
	}

	if want := filepath.Join(dir, "library-2026-12-21.db"); path != want {
		t.Errorf("path = %q, want %q", path, want)
	}
	if got.Tweet.Text != "gopher tunnels" {
		t.Errorf("backed-up text = %q, want %q", got.Tweet.Text, "gopher tunnels")
	}
}

func TestBackupReplacesAnEarlierCopyFromTheSameDay(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "lib.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	dir := t.TempDir()
	if _, err := s.Backup(dir, time.Date(2026, 12, 21, 9, 0, 0, 0, time.Local)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Ingest([]xparse.Entry{entry("2", 20, "webgpu shaders", false)}, time.Unix(200, 0)); err != nil {
		t.Fatal(err)
	}

	path, err := s.Backup(dir, time.Date(2026, 12, 21, 21, 0, 0, 0, time.Local))
	if err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	copy, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer copy.Close()
	_, getErr := copy.Get("2")

	if getErr != nil {
		t.Errorf("later copy lacks the bookmark added since the first: %v", getErr)
	}
	if len(files) != 1 {
		t.Errorf("folder holds %d files, want 1", len(files))
	}
}

func TestBackupFailsWhenTheFolderCannotBeMade(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "lib.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	file := filepath.Join(t.TempDir(), "not-a-folder")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	_, err = s.Backup(filepath.Join(file, "roost"), time.Date(2026, 12, 21, 9, 0, 0, 0, time.Local))

	if err == nil {
		t.Error("Backup into a path under a file succeeded, want an error")
	}
}

func TestPruneBackupsKeepsTheNewestFourteenDays(t *testing.T) {
	dir := t.TempDir()
	for day := 1; day <= 16; day++ {
		name := time.Date(2026, 12, day, 0, 0, 0, 0, time.Local).Format("library-2006-01-02.db")
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := PruneBackups(dir); err != nil {
		t.Fatal(err)
	}
	_, oldest := os.Stat(filepath.Join(dir, "library-2026-12-02.db"))
	_, kept := os.Stat(filepath.Join(dir, "library-2026-12-03.db"))
	_, other := os.Stat(filepath.Join(dir, "notes.txt"))

	if !os.IsNotExist(oldest) {
		t.Errorf("15th newest copy still there (stat error %v)", oldest)
	}
	if kept != nil {
		t.Errorf("14th newest copy deleted: %v", kept)
	}
	if other != nil {
		t.Errorf("unrelated file deleted: %v", other)
	}
}

func TestLastBackupIsTheNewestBackupToTheChosenFolder(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "lib.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.SaveSettings(Settings{BackupDir: "/backups/roost"}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordBackup(Backup{Dir: "/backups/roost", FinishedAt: time.UnixMilli(1000)}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordBackup(Backup{Dir: "/backups/roost", FinishedAt: time.UnixMilli(2000), Error: "no space left on device"}); err != nil {
		t.Fatal(err)
	}

	got, err := s.LastBackup()
	if err != nil {
		t.Fatal(err)
	}

	want := Backup{Dir: "/backups/roost", FinishedAt: time.UnixMilli(2000), Error: "no space left on device"}
	if got == nil || *got != want {
		t.Errorf("LastBackup() = %+v, want %+v", got, want)
	}
}

func TestLastBackupIgnoresBackupsToAnEarlierFolder(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "lib.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.RecordBackup(Backup{Dir: "/old/roost", FinishedAt: time.UnixMilli(1000), Error: "permission denied"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSettings(Settings{BackupDir: "/new/roost"}); err != nil {
		t.Fatal(err)
	}

	got, err := s.LastBackup()
	if err != nil {
		t.Fatal(err)
	}

	if got != nil {
		t.Errorf("LastBackup() = %+v, want nil", got)
	}
}

func TestLastBackupIsNilWhenBackupsAreOff(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "lib.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.RecordBackup(Backup{Dir: "/backups/roost", FinishedAt: time.UnixMilli(1000), Error: "permission denied"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSettings(Settings{BackupDir: ""}); err != nil {
		t.Fatal(err)
	}

	got, err := s.LastBackup()
	if err != nil {
		t.Fatal(err)
	}

	if got != nil {
		t.Errorf("LastBackup() = %+v, want nil", got)
	}
}
