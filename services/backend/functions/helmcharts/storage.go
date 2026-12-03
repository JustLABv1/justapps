package helmcharts

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/google/uuid"
)

var unsafeFileChars = regexp.MustCompile(`[^A-Za-z0-9._+-]`)

// chartsRoot is where chart packages live below the backend data path.
func chartsRoot(dataPath string) string {
	return filepath.Join(dataPath, "charts")
}

// storePackage writes a package atomically and returns its path relative to
// the data path.
func storePackage(dataPath string, chartID uuid.UUID, version string, data []byte) (string, error) {
	relative := filepath.Join("charts", chartID.String(), unsafeFileChars.ReplaceAllString(version, "_")+".tgz")
	target := filepath.Join(dataPath, relative)
	if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
		return "", fmt.Errorf("Chart-Verzeichnis konnte nicht angelegt werden: %w", err)
	}
	temp, err := os.CreateTemp(filepath.Dir(target), ".upload-*")
	if err != nil {
		return "", fmt.Errorf("Chart konnte nicht gespeichert werden: %w", err)
	}
	tempName := temp.Name()
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		os.Remove(tempName)
		return "", fmt.Errorf("Chart konnte nicht gespeichert werden: %w", err)
	}
	if err := temp.Close(); err != nil {
		os.Remove(tempName)
		return "", err
	}
	if err := os.Rename(tempName, target); err != nil {
		os.Remove(tempName)
		return "", fmt.Errorf("Chart konnte nicht gespeichert werden: %w", err)
	}
	return relative, nil
}

// PackagePath resolves a stored relative path and makes sure it stays inside
// the charts directory.
func PackagePath(dataPath, relative string) (string, error) {
	root, err := filepath.Abs(chartsRoot(dataPath))
	if err != nil {
		return "", err
	}
	full, err := filepath.Abs(filepath.Join(dataPath, relative))
	if err != nil {
		return "", err
	}
	if rel, err := filepath.Rel(root, full); err != nil || rel == "." || filepath.IsAbs(rel) || len(rel) >= 2 && rel[:2] == ".." {
		return "", fmt.Errorf("ungültiger Chart-Pfad")
	}
	return full, nil
}

func removePackage(dataPath, relative string) {
	if relative == "" {
		return
	}
	if full, err := PackagePath(dataPath, relative); err == nil {
		_ = os.Remove(full)
	}
}

// RemoveChartFiles deletes all stored packages of a chart.
func RemoveChartFiles(dataPath string, chartID uuid.UUID) {
	_ = os.RemoveAll(filepath.Join(chartsRoot(dataPath), chartID.String()))
}
