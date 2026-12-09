package storage

import (
	"encoding/json"
	"net/http"

	"github.com/kilerstack/kilerstack/internal/project"
)

// ServeDownload serves one object to the panel. The actor decides what is
// visible (the panel passes ServiceActor). It honors Range, ETag and ?download.
func (s *Service) ServeDownload(w http.ResponseWriter, r *http.Request, p *project.Project, a *Actor, bucket, name string) {
	(&handler{svc: s}).download(w, r, p, "authenticated", bucket, name, a)
}

// DecodeBucketPatch reads the JSON body of a bucket update.
func DecodeBucketPatch(raw map[string]json.RawMessage) (BucketPatch, error) {
	return decodeBucketPatch(raw)
}

// DecodeSizeLimit reads a file_size_limit value: a number, "1MB" or null.
func DecodeSizeLimit(v json.RawMessage) (*int64, error) { return decodeSizeLimit(v) }

// WriteError writes err as the storage JSON error body.
func WriteError(w http.ResponseWriter, err error) { writeError(w, err) }

// MaxFileSize is the global upload limit in bytes.
func (s *Service) MaxFileSize() int64 { return s.limit() }
