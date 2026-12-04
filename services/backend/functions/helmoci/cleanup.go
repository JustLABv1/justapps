package helmoci

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// CleanupStaging removes abandoned sessions and staged blobs even when their
// app receives no more uploads. Published artifacts live outside this tree.
func CleanupStaging(root string) error {
	apps, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, app := range apps {
		if !app.IsDir() {
			continue
		}
		dir := filepath.Join(root, app.Name())
		lock, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return err
		}
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			lock.Close()
			continue
		}
		err = filepath.WalkDir(dir, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() || (!strings.HasSuffix(entry.Name(), ".upload") && !strings.HasSuffix(entry.Name(), ".blob")) {
				return nil
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if time.Since(info.ModTime()) > time.Hour {
				return os.Remove(path)
			}
			return nil
		})
		_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		lock.Close()
		if err != nil {
			return err
		}
	}
	return nil
}
