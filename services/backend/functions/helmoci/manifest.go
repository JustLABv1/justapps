// Package helmoci implements the Helm subset of the OCI Distribution API.
package helmoci

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"justapps-backend/functions/helmcharts"
)

const (
	ManifestType   = "application/vnd.oci.image.manifest.v1+json"
	ConfigType     = "application/vnd.cncf.helm.config.v1+json"
	ChartType      = "application/vnd.cncf.helm.chart.content.v1.tar+gzip"
	ProvenanceType = "application/vnd.cncf.helm.chart.provenance.v1.prov"
)

var digestPattern = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
var repositoryPattern = regexp.MustCompile(`^apps/([a-z0-9][a-z0-9._-]*)/([a-z0-9][a-z0-9._-]*)$`)
var unassignedPattern = regexp.MustCompile(`^charts/([a-z0-9][a-z0-9._-]*)$`)
var spacePattern = regexp.MustCompile(`^spaces/([a-f0-9-]{36})/charts/([a-z0-9][a-z0-9._-]*)$`)
var tagPattern = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$`)

var ErrNotFound = errors.New("OCI object not found")
var ErrConflict = errors.New("chart version or name already exists")

type Descriptor struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
}
type Manifest struct {
	SchemaVersion int          `json:"schemaVersion"`
	MediaType     string       `json:"mediaType"`
	Config        Descriptor   `json:"config"`
	Layers        []Descriptor `json:"layers"`
}
type Artifact struct {
	Manifest   []byte
	Config     []byte
	Chart      []byte
	Provenance []byte
	Info       helmcharts.ChartInfo
}

func Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}
func Repository(repo string) (app, chart string, ok bool) {
	parts := repositoryPattern.FindStringSubmatch(repo)
	if parts == nil {
		if space := spacePattern.FindStringSubmatch(repo); space != nil {
			return "", space[2], true
		}
		if standalone := unassignedPattern.FindStringSubmatch(repo); standalone != nil {
			return "", standalone[1], true
		}
		return "", "", false
	}
	return parts[1], parts[2], true
}
func ValidReference(ref string) bool {
	return digestPattern.MatchString(ref) || tagPattern.MatchString(ref)
}

// Validate checks every descriptor against the uploaded bytes, and binds the
// manifest tag, config and repository to Chart.yaml rather than trusting clients.
func Validate(repo, ref string, raw []byte, blob func(string) ([]byte, error)) (Artifact, error) {
	var a Artifact
	_, name, ok := Repository(repo)
	if !ok || !ValidReference(ref) {
		return a, errors.New("invalid repository or reference")
	}
	var m Manifest
	if json.Unmarshal(raw, &m) != nil || m.SchemaVersion != 2 || (m.MediaType != "" && m.MediaType != ManifestType) || m.Config.MediaType != ConfigType || len(m.Layers) < 1 || len(m.Layers) > 2 {
		return a, errors.New("only OCI Helm chart manifests are supported")
	}
	read := func(d Descriptor) ([]byte, error) {
		if !digestPattern.MatchString(d.Digest) || d.Size < 0 {
			return nil, errors.New("invalid descriptor")
		}
		b, err := blob(d.Digest)
		if err != nil {
			return nil, errors.New("referenced blob is unavailable")
		}
		if int64(len(b)) != d.Size || Digest(b) != d.Digest {
			return nil, errors.New("blob digest or size mismatch")
		}
		return b, nil
	}
	if m.Config.Size > 1024*1024 {
		return a, errors.New("Helm config exceeds 1 MiB")
	}
	var err error
	if a.Config, err = read(m.Config); err != nil {
		return a, err
	}
	for _, d := range m.Layers {
		switch d.MediaType {
		case ChartType:
			if a.Chart != nil {
				return a, errors.New("duplicate chart layer")
			}
			a.Chart, err = read(d)
		case ProvenanceType:
			if d.Size > 1024*1024 {
				return a, errors.New("Helm provenance exceeds 1 MiB")
			}
			if a.Provenance != nil {
				return a, errors.New("duplicate provenance layer")
			}
			a.Provenance, err = read(d)
		default:
			return a, errors.New("unsupported layer media type")
		}
		if err != nil {
			return a, err
		}
	}
	if len(a.Chart) == 0 {
		return a, errors.New("chart layer is required")
	}
	if a.Info, err = helmcharts.InspectPackage(a.Chart); err != nil {
		return a, err
	}
	var config struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if json.Unmarshal(a.Config, &config) != nil || config.Name != a.Info.Name || config.Version != a.Info.Version || name != a.Info.Name {
		return a, errors.New("repository, config and Chart.yaml must name the same chart and version")
	}
	tag := strings.ReplaceAll(a.Info.Version, "+", "_")
	if ref != tag && ref != Digest(raw) {
		return a, fmt.Errorf("manifest reference must be %s or its digest", tag)
	}
	a.Manifest = raw
	return a, nil
}
