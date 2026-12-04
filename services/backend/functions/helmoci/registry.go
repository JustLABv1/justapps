package helmoci

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
)

// Store is scoped to the authorized app by the HTTP adapter. Staged data is
// repository-scoped too, so knowing another app's digest never grants access.
type Store interface {
	Manifest(context.Context, string) ([]byte, error)
	Blob(context.Context, string) ([]byte, error)
	Tags(context.Context) ([]string, error)
	Publish(context.Context, Artifact) error
}

type Registry struct {
	Store         Store
	Root          string
	MaxBytes      int64
	StagingAccess bool
	StagingScope  string
}

func Error(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]string{{"code": code, "message": message}}})
}

// Route returns the repository and operation from a Distribution API path.
func Route(path string) (repo, operation, ref string, ok bool) {
	path = strings.TrimPrefix(path, "/v2/")
	for _, marker := range []string{"/blobs/uploads/", "/manifests/", "/blobs/", "/tags/"} {
		if before, after, found := strings.Cut(path, marker); found {
			if _, _, valid := Repository(before); !valid {
				return "", "", "", false
			}
			return before, strings.Trim(marker, "/"), after, true
		}
	}
	return "", "", "", false
}

func (r Registry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
	repo, op, ref, ok := Route(req.URL.Path)
	if !ok {
		Error(w, 404, "NAME_UNKNOWN", "expected apps/<app-id>/<chart-name>")
		return
	}
	if r.MaxBytes <= 0 {
		r.MaxBytes = 10 * 1024 * 1024
	}
	switch op {
	case "blobs/uploads":
		r.upload(w, req, repo, ref)
	case "blobs":
		if req.Method != "GET" && req.Method != "HEAD" {
			methodError(w)
			return
		}
		if !digestPattern.MatchString(ref) {
			Error(w, 400, "DIGEST_INVALID", "expected sha256 digest")
			return
		}
		data, err := r.blob(req.Context(), repo, ref)
		if err != nil {
			r.readError(w, err, "BLOB_UNKNOWN")
			return
		}
		serveBytes(w, req, data, "application/octet-stream")
	case "manifests":
		if !ValidReference(ref) {
			Error(w, 400, "TAG_INVALID", "invalid reference")
			return
		}
		if req.Method == "PUT" {
			data, err := io.ReadAll(io.LimitReader(req.Body, 1024*1024+1))
			if err != nil || len(data) > 1024*1024 {
				Error(w, 413, "MANIFEST_INVALID", "manifest too large")
				return
			}
			artifact, err := Validate(repo, ref, data, func(d string) ([]byte, error) { return r.blob(req.Context(), repo, d) })
			if err != nil {
				Error(w, 400, "MANIFEST_INVALID", err.Error())
				return
			}
			if err := r.Store.Publish(req.Context(), artifact); err != nil {
				if errors.Is(err, ErrConflict) {
					Error(w, 409, "MANIFEST_INVALID", "chart version or name already exists; use a new version")
				} else {
					Error(w, 500, "UNKNOWN", "chart could not be published")
				}
				return
			}
			w.Header().Set("Docker-Content-Digest", Digest(data))
			w.Header().Set("Location", "/v2/"+repo+"/manifests/"+Digest(data))
			w.WriteHeader(http.StatusCreated)
			// Staging files expire independently. Keeping them until expiry avoids
			// racing a second in-flight push that references the same layers.
		} else if req.Method == "GET" || req.Method == "HEAD" {
			data, err := r.Store.Manifest(req.Context(), ref)
			if err != nil {
				r.readError(w, err, "MANIFEST_UNKNOWN")
				return
			}
			serveBytes(w, req, data, ManifestType)
		} else {
			methodError(w)
		}
	case "tags":
		if ref != "list" || req.Method != "GET" {
			Error(w, 404, "UNSUPPORTED", "unsupported tags operation")
			return
		}
		tags, err := r.Store.Tags(req.Context())
		if err != nil {
			r.readError(w, err, "NAME_UNKNOWN")
			return
		}
		sort.Strings(tags)
		start := sort.SearchStrings(tags, req.URL.Query().Get("last"))
		if start < len(tags) && tags[start] == req.URL.Query().Get("last") {
			start++
		}
		tags = tags[start:]
		if tags == nil {
			tags = []string{}
		}
		if n := req.URL.Query().Get("n"); n != "" {
			count, err := strconv.Atoi(n)
			if err != nil || count <= 0 {
				Error(w, 400, "TAG_INVALID", "n must be positive")
				return
			}
			if count < len(tags) {
				tags = tags[:count]
				w.Header().Set("Link", fmt.Sprintf("</v2/%s/tags/list?n=%d&last=%s>; rel=\"next\"", repo, count, url.QueryEscape(tags[len(tags)-1])))
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"name": repo, "tags": tags})
	default:
		Error(w, 404, "UNSUPPORTED", "unsupported operation")
	}
}
func methodError(w http.ResponseWriter) { Error(w, 405, "UNSUPPORTED", "unsupported method") }
func (r Registry) readError(w http.ResponseWriter, err error, code string) {
	if errors.Is(err, ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		Error(w, 404, code, "object not found")
	} else {
		Error(w, 500, "UNKNOWN", "registry storage failed")
	}
}
func serveBytes(w http.ResponseWriter, req *http.Request, data []byte, mediaType string) {
	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("Docker-Content-Digest", Digest(data))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	// ServeContent also handles byte ranges and conditional requests.
	http.ServeContent(w, req, "", time.Time{}, bytes.NewReader(data))
}
func (r Registry) appDirectory(repo string) string {
	app, _, _ := Repository(repo)
	if r.StagingScope != "" {
		app = r.StagingScope
	}
	return filepath.Join(r.Root, strings.TrimPrefix(Digest([]byte(app)), "sha256:"))
}
func (r Registry) directory(repo string) string {
	return filepath.Join(r.appDirectory(repo), strings.TrimPrefix(Digest([]byte(repo)), "sha256:"))
}
func (r Registry) blob(ctx context.Context, repo, digest string) ([]byte, error) {
	// Committed blobs take precedence over temporary uploads.
	data, err := r.Store.Blob(ctx, digest)
	if err == nil {
		return data, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if !r.StagingAccess {
		return nil, ErrNotFound
	}
	data, err = os.ReadFile(filepath.Join(r.directory(repo), strings.TrimPrefix(digest, "sha256:")+".blob"))
	if os.IsNotExist(err) {
		return nil, ErrNotFound
	}
	return data, err
}

// Staging is shared-volume backed like chart packages. flock serializes chunk
// appends across processes. At most 64 staged objects per app are kept;
// abandoned uploads and unreferenced blobs expire after one hour.
func (r Registry) upload(w http.ResponseWriter, req *http.Request, repo, id string) {
	dir := r.directory(repo)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		Error(w, 500, "UNKNOWN", "upload storage unavailable")
		return
	}
	// An app lock makes quota checks and new session creation atomic.
	lock, err := os.OpenFile(filepath.Join(r.appDirectory(repo), ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		Error(w, 500, "UNKNOWN", "upload storage unavailable")
		return
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		Error(w, 500, "UNKNOWN", "upload lock failed")
		return
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)

	count := 0
	err = filepath.WalkDir(r.appDirectory(repo), func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || entry.Name() == ".lock" {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if time.Since(info.ModTime()) > time.Hour {
			return os.Remove(path)
		}
		count++
		return nil
	})
	if err != nil {
		Error(w, 500, "UNKNOWN", "upload storage unavailable")
		return
	}

	if req.Method == "POST" && id == "" {
		if count >= 64 {
			Error(w, 429, "TOOMANYREQUESTS", "too many staged uploads for this app; retry after expiry")
			return
		}
		id = uuid.NewString()
	} else if parsed, err := uuid.Parse(id); err != nil || parsed.String() != id {
		Error(w, 404, "BLOB_UPLOAD_UNKNOWN", "unknown upload")
		return
	}
	target := filepath.Join(dir, id+".upload")
	flags := os.O_RDWR
	if req.Method == "POST" {
		flags |= os.O_CREATE | os.O_EXCL
	}
	file, err := os.OpenFile(target, flags, 0o600)
	if err != nil {
		Error(w, 404, "BLOB_UPLOAD_UNKNOWN", "unknown upload")
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		Error(w, 500, "UNKNOWN", "upload storage failed")
		return
	}
	size := info.Size()
	location := "/v2/" + repo + "/blobs/uploads/" + id
	w.Header().Set("Location", location)
	w.Header().Set("Docker-Upload-UUID", id)
	switch req.Method {
	case "DELETE":
		_ = os.Remove(target)
		w.WriteHeader(http.StatusNoContent)
	case "GET":
		w.Header().Set("Range", uploadRange(size))
		w.WriteHeader(http.StatusNoContent)
	case "POST", "PATCH", "PUT":
		if contentRange := req.Header.Get("Content-Range"); contentRange != "" {
			var start, end int64
			if _, err := fmt.Sscanf(contentRange, "%d-%d", &start, &end); err != nil || start != size || end < start || (req.ContentLength >= 0 && end-start+1 != req.ContentLength) {
				w.Header().Set("Range", uploadRange(size))
				Error(w, 416, "RANGE_INVALID", "incorrect upload offset")
				return
			}
		}
		if size > r.MaxBytes {
			Error(w, 413, "SIZE_INVALID", "upload exceeds chart size limit")
			return
		}
		_, _ = file.Seek(0, io.SeekEnd)
		n, err := io.Copy(file, io.LimitReader(req.Body, r.MaxBytes-size+1))
		if err != nil {
			_ = file.Truncate(size)
			Error(w, 400, "BLOB_UPLOAD_INVALID", "upload interrupted")
			return
		}
		size += n
		if size > r.MaxBytes {
			_ = os.Remove(target)
			Error(w, 413, "SIZE_INVALID", "upload exceeds chart size limit")
			return
		}
		w.Header().Set("Range", uploadRange(size))
		digest := req.URL.Query().Get("digest")
		if req.Method != "PUT" && !(req.Method == "POST" && digest != "") {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if !digestPattern.MatchString(digest) {
			Error(w, 400, "DIGEST_INVALID", "expected sha256 digest")
			return
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			Error(w, 500, "UNKNOWN", "upload storage failed")
			return
		}
		data, err := io.ReadAll(file)
		if err != nil {
			Error(w, 500, "UNKNOWN", "upload storage failed")
			return
		}
		if Digest(data) != digest {
			Error(w, 400, "DIGEST_INVALID", "digest mismatch")
			return
		}
		if err := file.Close(); err != nil {
			Error(w, 500, "UNKNOWN", "upload storage failed")
			return
		}
		if err := os.Rename(target, filepath.Join(dir, strings.TrimPrefix(digest, "sha256:")+".blob")); err != nil {
			Error(w, 500, "UNKNOWN", "upload storage failed")
			return
		}
		w.Header().Set("Docker-Content-Digest", digest)
		w.Header().Set("Location", "/v2/"+repo+"/blobs/"+digest)
		w.WriteHeader(http.StatusCreated)
	default:
		methodError(w)
	}
}
func uploadRange(size int64) string {
	if size == 0 {
		return "0-0"
	}
	return fmt.Sprintf("0-%d", size-1)
}
