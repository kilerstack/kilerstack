package storage

// Resumable uploads (TUS 1.0.0, the protocol of tus-js-client and of Supabase's /upload/resumable).
//
//	OPTIONS /upload/resumable             capabilities
//	POST    /upload/resumable             create; Upload-Length and Upload-Metadata (bucketName, objectName, contentType, cacheControl)
//	HEAD    /upload/resumable/<id>        Upload-Offset
//	PATCH   /upload/resumable/<id>        append at Upload-Offset; the last chunk stores the object
//	DELETE  /upload/resumable/<id>        cancel
//
// The caller's JWT decides, as for a normal upload: the INSERT (and with x-upsert, UPDATE) policies of
// storage.objects are checked when the upload is created and again when the last chunk arrives.
// Chunks wait in <storage>/<ref>/.tus until the upload is complete. An upload expires after 24 hours.
// Not implemented: Upload-Defer-Length, concatenation, checksums.

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kilerstack/kilerstack/internal/project"
)

const (
	tusVersion = "1.0.0"
	tusTTL     = 24 * time.Hour
	tusDirName = ".tus"
)

var tusIDRe = regexp.MustCompile(`^[0-9a-f]{48}$`)

type tusState struct {
	ID           string    `json:"id"`
	Bucket       string    `json:"bucket"`
	Name         string    `json:"name"`
	ContentType  string    `json:"content_type"`
	CacheControl string    `json:"cache_control"`
	Length       int64     `json:"length"`
	Offset       int64     `json:"offset"`
	Upsert       bool      `json:"upsert"`
	Role         string    `json:"role"`
	Sub          string    `json:"sub"`
	Created      time.Time `json:"created"`
}

var tusLocks sync.Map // "<ref>/<upload id>" -> *sync.Mutex: one PATCH at a time per upload

// tusLock locks one upload. Callers check the id format first, and forget the
// lock when the upload does not exist: otherwise random ids from anyone with
// the anon key would fill the map forever.
func tusLock(key string) func() {
	v, _ := tusLocks.LoadOrStore(key, &sync.Mutex{})
	m := v.(*sync.Mutex)
	m.Lock()
	return m.Unlock
}

func (s *Service) tusDir(ref string) (string, error) {
	if !project.ValidRef(ref) {
		return "", errors.New("storage: bad project ref")
	}
	return filepath.Join(s.root, ref, tusDirName), nil
}

func (s *Service) tusLoad(ref, id string) (*tusState, error) {
	if !tusIDRe.MatchString(id) {
		return nil, os.ErrNotExist
	}
	dir, err := s.tusDir(ref)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(dir, id+".json"))
	if err != nil {
		return nil, err
	}
	var st tusState
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, err
	}
	if time.Since(st.Created) > tusTTL {
		s.tusRemove(ref, id)
		return nil, os.ErrNotExist
	}
	return &st, nil
}

func (s *Service) tusSave(ref string, st *tusState) error {
	dir, err := s.tusDir(ref)
	if err != nil {
		return err
	}
	b, _ := json.Marshal(st)
	tmp := filepath.Join(dir, st.ID+".json.tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, st.ID+".json"))
}

func (s *Service) tusRemove(ref, id string) {
	if dir, err := s.tusDir(ref); err == nil && tusIDRe.MatchString(id) {
		os.Remove(filepath.Join(dir, id+".json"))
		os.Remove(filepath.Join(dir, id+".bin"))
		tusLocks.Delete(ref + "/" + id)
	}
}

// tusSweep removes expired uploads of a project (called when one is created).
func (s *Service) tusSweep(ref string) {
	dir, err := s.tusDir(ref)
	if err != nil {
		return
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	n := 0
	for _, e := range ents {
		if n++; n > 500 {
			return
		}
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > tusTTL+time.Hour {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func tusHeaders(w http.ResponseWriter, max int64) {
	h := w.Header()
	h.Set("Tus-Resumable", tusVersion)
	h.Set("Tus-Version", tusVersion)
	h.Set("Tus-Extension", "creation,creation-with-upload,expiration,termination")
	if max > 0 {
		h.Set("Tus-Max-Size", strconv.FormatInt(max, 10))
	}
}

func tusQuotaErr(w http.ResponseWriter, err error) {
	w.Header().Set("Tus-Resumable", tusVersion)
	writeError(w, err)
}

func tusErr(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Tus-Resumable", tusVersion)
	writeError(w, newErr(status, "tus", msg))
}

// parseTusMetadata reads "key base64value,key2 base64value2".
func parseTusMetadata(h string) map[string]string {
	m := map[string]string{}
	for _, part := range strings.Split(h, ",") {
		kv := strings.Fields(strings.TrimSpace(part))
		if len(kv) == 0 {
			continue
		}
		v := ""
		if len(kv) > 1 {
			if b, err := base64.StdEncoding.DecodeString(kv[1]); err == nil {
				v = string(b)
			} else if b, err := base64.RawStdEncoding.DecodeString(kv[1]); err == nil {
				v = string(b)
			}
		}
		m[kv[0]] = v
	}
	return m
}

func (h *handler) tus(w http.ResponseWriter, r *http.Request, p *project.Project, sub []string) {
	if r.Method == http.MethodOptions {
		tusHeaders(w, h.svc.limit())
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if v := r.Header.Get("Tus-Resumable"); v != tusVersion {
		w.Header().Set("Tus-Version", tusVersion)
		tusErr(w, http.StatusPreconditionFailed, "Tus-Resumable must be "+tusVersion)
		return
	}
	actor, aerr := actorFromRequest(r, p)
	if aerr != nil {
		writeError(w, aerr)
		return
	}
	switch {
	case len(sub) == 0 || sub[0] == "":
		if r.Method == http.MethodPost {
			h.tusCreate(w, r, p, actor)
			return
		}
	case len(sub) == 1:
		switch r.Method {
		case http.MethodHead:
			h.tusHead(w, p, sub[0])
			return
		case http.MethodPatch:
			h.tusPatch(w, r, p, actor, sub[0])
			return
		case http.MethodDelete:
			h.tusDelete(w, p, actor, sub[0])
			return
		}
	}
	methodNotAllowed(w)
}

func (h *handler) tusCreate(w http.ResponseWriter, r *http.Request, p *project.Project, actor *Actor) {
	if r.Header.Get("Upload-Defer-Length") != "" {
		tusErr(w, http.StatusBadRequest, "Upload-Defer-Length is not supported: send Upload-Length")
		return
	}
	length, err := strconv.ParseInt(r.Header.Get("Upload-Length"), 10, 64)
	if err != nil || length < 0 {
		tusErr(w, http.StatusBadRequest, "Upload-Length is required")
		return
	}
	md := parseTusMetadata(r.Header.Get("Upload-Metadata"))
	bucket, name := md["bucketName"], md["objectName"]
	if bucket == "" || name == "" {
		tusErr(w, http.StatusBadRequest, "Upload-Metadata needs bucketName and objectName")
		return
	}
	if e := validObjectName(name); e != nil {
		writeError(w, e)
		return
	}
	ct := md["contentType"]
	if ct == "" {
		ct = mime.TypeByExtension(filepath.Ext(name))
	}
	upsert := upsertHeader(r)
	b, berr := h.svc.bucketInfo(r.Context(), p, bucket)
	if berr != nil {
		writeError(w, berr)
		return
	}
	if length > h.svc.effectiveLimit(b) {
		writeError(w, errTooLarge)
		return
	}
	if ct != "" && !mimeAllowed(b.AllowedMimeTypes, ct) {
		writeError(w, newErr(http.StatusUnsupportedMediaType, "invalid_mime_type", "mime type "+strings.SplitN(ct, ";", 2)[0]+" is not supported"))
		return
	}
	if err := h.svc.CanUpload(r.Context(), p, actor, bucket, name, upsert); err != nil {
		writeError(w, err)
		return
	}
	replBucket, replName := "", ""
	if upsert {
		replBucket, replName = bucket, name
	}
	if err := h.svc.checkQuota(r.Context(), p, length, replBucket, replName, ""); err != nil {
		tusQuotaErr(w, err)
		return
	}
	dir, derr := h.svc.tusDir(p.Ref)
	if derr != nil {
		writeError(w, derr)
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		writeError(w, err)
		return
	}
	h.svc.tusSweep(p.Ref)
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		writeError(w, err)
		return
	}
	st := &tusState{ID: hex.EncodeToString(raw[:]), Bucket: bucket, Name: name, ContentType: ct,
		CacheControl: normalizeCacheControl(md["cacheControl"]), Length: length, Upsert: upsert,
		Role: actor.Role, Sub: actor.Sub, Created: time.Now()}
	f, ferr := os.OpenFile(filepath.Join(dir, st.ID+".bin"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if ferr != nil {
		writeError(w, ferr)
		return
	}
	f.Close()
	if err := h.svc.tusSave(p.Ref, st); err != nil {
		h.svc.tusRemove(p.Ref, st.ID)
		writeError(w, err)
		return
	}
	tusHeaders(w, h.svc.limit())
	// A relative Location: the client resolves it against the URL it used, which works in path mode and host mode.
	w.Header().Set("Location", "resumable/"+st.ID)
	w.Header().Set("Upload-Expires", st.Created.Add(tusTTL).UTC().Format(http.TimeFormat))
	if length == 0 {
		// An empty file is complete at once.
		if err := h.tusFinish(r, p, actor, st); err != nil {
			h.svc.tusRemove(p.Ref, st.ID)
			writeError(w, err)
			return
		}
		w.Header().Set("Upload-Offset", "0")
	}
	if r.ContentLength > 0 && strings.HasPrefix(r.Header.Get("Content-Type"), "application/offset+octet-stream") && length > 0 {
		// creation-with-upload: the first chunk is in the POST body
		off, perr := h.tusAppend(w, r, p, actor, st)
		if perr {
			return
		}
		w.Header().Set("Upload-Offset", strconv.FormatInt(off, 10))
	}
	w.WriteHeader(http.StatusCreated)
}

func (h *handler) tusHead(w http.ResponseWriter, p *project.Project, id string) {
	st, err := h.svc.tusLoad(p.Ref, id)
	if err != nil {
		tusErr(w, http.StatusNotFound, "Upload not found or expired")
		return
	}
	w.Header().Set("Tus-Resumable", tusVersion)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Upload-Offset", strconv.FormatInt(st.Offset, 10))
	w.Header().Set("Upload-Length", strconv.FormatInt(st.Length, 10))
	w.Header().Set("Upload-Expires", st.Created.Add(tusTTL).UTC().Format(http.TimeFormat))
	w.WriteHeader(http.StatusOK)
}

func sameCaller(st *tusState, a *Actor) bool { return st.Role == a.Role && st.Sub == a.Sub }

func (h *handler) tusPatch(w http.ResponseWriter, r *http.Request, p *project.Project, actor *Actor, id string) {
	if !tusIDRe.MatchString(id) {
		tusErr(w, http.StatusNotFound, "Upload not found or expired")
		return
	}
	lockKey := p.Ref + "/" + id
	unlock := tusLock(lockKey)
	defer unlock()
	st, err := h.svc.tusLoad(p.Ref, id)
	if err != nil {
		tusLocks.Delete(lockKey)
		tusErr(w, http.StatusNotFound, "Upload not found or expired")
		return
	}
	if !sameCaller(st, actor) {
		tusErr(w, http.StatusForbidden, "This upload belongs to another caller")
		return
	}
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/offset+octet-stream" {
		tusErr(w, http.StatusUnsupportedMediaType, "Content-Type must be application/offset+octet-stream")
		return
	}
	off, perr := strconv.ParseInt(r.Header.Get("Upload-Offset"), 10, 64)
	if perr != nil || off != st.Offset {
		tusErr(w, http.StatusConflict, "Upload-Offset does not match the server: ask with HEAD")
		return
	}
	// Other uploads may have used the space since the create.
	replBucket, replName := "", ""
	if st.Upsert {
		replBucket, replName = st.Bucket, st.Name
	}
	if err := h.svc.checkQuota(r.Context(), p, st.Length, replBucket, replName, st.ID); err != nil {
		tusQuotaErr(w, err)
		return
	}
	end, stop := h.tusAppend(w, r, p, actor, st)
	if stop {
		return
	}
	tusHeaders(w, 0)
	w.Header().Set("Upload-Offset", strconv.FormatInt(end, 10))
	w.Header().Set("Upload-Expires", st.Created.Add(tusTTL).UTC().Format(http.TimeFormat))
	w.WriteHeader(http.StatusNoContent)
}

// tusAppend writes the request body at the current offset. When the upload is complete it stores the object.
// It returns the new offset, or stop=true when it already answered with an error.
func (h *handler) tusAppend(w http.ResponseWriter, r *http.Request, p *project.Project, actor *Actor, st *tusState) (int64, bool) {
	dir, _ := h.svc.tusDir(p.Ref)
	f, err := os.OpenFile(filepath.Join(dir, st.ID+".bin"), os.O_WRONLY, 0o600)
	if err != nil {
		tusErr(w, http.StatusNotFound, "Upload data is missing")
		return 0, true
	}
	defer f.Close()
	if err := f.Truncate(st.Offset); err != nil { // forget bytes of an earlier chunk that was cut off
		writeError(w, err)
		return 0, true
	}
	if _, err := f.Seek(st.Offset, io.SeekStart); err != nil {
		writeError(w, err)
		return 0, true
	}
	remaining := st.Length - st.Offset
	n, cerr := io.Copy(f, io.LimitReader(r.Body, remaining+1))
	if n > remaining {
		f.Truncate(st.Offset)
		tusErr(w, http.StatusRequestEntityTooLarge, "The chunk is longer than the declared Upload-Length")
		return 0, true
	}
	// A cut connection keeps what arrived: the client asks with HEAD and continues.
	st.Offset += n
	if err := h.svc.tusSave(p.Ref, st); err != nil {
		writeError(w, err)
		return 0, true
	}
	if cerr != nil {
		return st.Offset, true // the connection is gone: nothing to answer
	}
	if st.Offset == st.Length {
		if err := h.tusFinish(r, p, actor, st); err != nil {
			h.svc.tusRemove(p.Ref, st.ID)
			writeError(w, err)
			return 0, true
		}
	}
	return st.Offset, false
}

// tusFinish stores the finished upload as an object (RLS runs again) and removes the chunks.
func (h *handler) tusFinish(r *http.Request, p *project.Project, actor *Actor, st *tusState) error {
	dir, _ := h.svc.tusDir(p.Ref)
	f, err := os.Open(filepath.Join(dir, st.ID+".bin"))
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := h.svc.Upload(r.Context(), p, actor, st.Bucket, st.Name, f, UploadOptions{
		Upsert: st.Upsert, ContentType: st.ContentType, CacheControl: st.CacheControl, Size: st.Length, tusID: st.ID,
	}); err != nil {
		return err
	}
	f.Close()
	h.svc.tusRemove(p.Ref, st.ID)
	return nil
}

func (h *handler) tusDelete(w http.ResponseWriter, p *project.Project, actor *Actor, id string) {
	if !tusIDRe.MatchString(id) {
		tusErr(w, http.StatusNotFound, "Upload not found or expired")
		return
	}
	lockKey := p.Ref + "/" + id
	unlock := tusLock(lockKey)
	defer unlock()
	st, err := h.svc.tusLoad(p.Ref, id)
	if err != nil {
		tusLocks.Delete(lockKey)
		tusErr(w, http.StatusNotFound, "Upload not found or expired")
		return
	}
	if !sameCaller(st, actor) {
		tusErr(w, http.StatusForbidden, "This upload belongs to another caller")
		return
	}
	h.svc.tusRemove(p.Ref, id)
	w.Header().Set("Tus-Resumable", tusVersion)
	w.WriteHeader(http.StatusNoContent)
}
