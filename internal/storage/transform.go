package storage

// Image transforms: GET /render/image/{public|authenticated|sign}/<bucket>/<object>?width=&height=&resize=&quality=
// The options and URLs are the ones supabase-js builds for `transform`.
//
// JPEG, PNG, GIF (first frame) and WebP (read only) sources are supported. The output keeps the
// source type: JPEG stays JPEG, PNG stays PNG, GIF and WebP become PNG. There is no AVIF or WebP
// output (no pure Go encoder): `format=webp` and `format=avif` are accepted and answered in the source format. EXIF orientation of JPEGs is applied.
//
// Limits: a source of at most 25 MiB and 25 megapixels, a target of at most 2500 px per side,
// and a few transforms at a time (KILERSTACK_STORAGE_RENDER_CONCURRENCY, default 2).

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/internal/names"
	"github.com/kilerstack/kilerstack/internal/project"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // registers the WebP decoder
)

const (
	maxRenderSource = 25 << 20
	maxRenderPixels = 25_000_000
	maxRenderSide   = 2500
)

type transformOpts struct {
	Width, Height int
	Resize        string // cover (default), contain, fill
	Quality       int    // JPEG, 20-100, default 80
}

// parseTransform reads the options of a query string. It returns nil when there are none.
func parseTransform(q url.Values) (*transformOpts, *apiError) {
	if !q.Has("width") && !q.Has("height") && !q.Has("resize") && !q.Has("quality") && !q.Has("format") {
		return nil, nil
	}
	o := &transformOpts{Resize: "cover", Quality: 80}
	num := func(k string, min, max int) (int, *apiError) {
		v := q.Get(k)
		if v == "" {
			return 0, nil
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < min || n > max {
			return 0, badRequest(fmt.Sprintf("Invalid %s: use a whole number from %d to %d", k, min, max))
		}
		return n, nil
	}
	var e *apiError
	if o.Width, e = num("width", 1, maxRenderSide); e != nil {
		return nil, e
	}
	if o.Height, e = num("height", 1, maxRenderSide); e != nil {
		return nil, e
	}
	if o.Width == 0 && o.Height == 0 {
		return nil, badRequest("Give a width, a height or both")
	}
	if v := q.Get("quality"); v != "" {
		if o.Quality, e = num("quality", 20, 100); e != nil {
			return nil, e
		}
	}
	switch v := q.Get("resize"); v {
	case "", "cover", "contain", "fill":
		if v != "" {
			o.Resize = v
		}
	default:
		return nil, badRequest("Invalid resize: use cover, contain or fill")
	}
	switch q.Get("format") {
	case "", "origin", "webp", "avif":
		// webp and avif are accepted like on Supabase, but kilerstack has no encoder for them:
		// the answer keeps the source format, and Content-Type says which one it is.
	default:
		return nil, badRequest("Invalid format: use origin, webp or avif")
	}
	return o, nil
}

// encode is the query form that goes into a signed token and into the ETag.
func (o transformOpts) encode() string {
	v := url.Values{}
	if o.Width > 0 {
		v.Set("width", strconv.Itoa(o.Width))
	}
	if o.Height > 0 {
		v.Set("height", strconv.Itoa(o.Height))
	}
	v.Set("resize", o.Resize)
	v.Set("quality", strconv.Itoa(o.Quality))
	return v.Encode()
}

var renderSem chan struct{}

func init() {
	n := 2
	if v, err := strconv.Atoi(strings.TrimSpace(names.Getenv("KILERSTACK_STORAGE_RENDER_CONCURRENCY"))); err == nil && v > 0 && v <= 32 {
		n = v
	}
	renderSem = make(chan struct{}, n)
}

// render serves /render/image/<mode>/<bucket>/<name>.
func (h *handler) render(w http.ResponseWriter, r *http.Request, p *project.Project, sub []string) {
	if (r.Method != http.MethodGet && r.Method != http.MethodHead) || len(sub) < 4 || sub[0] != "image" {
		writeError(w, newErr(http.StatusNotFound, "not_found", "Route not found"))
		return
	}
	mode, bucket, name := sub[1], sub[2], strings.Join(sub[3:], "/")
	var opts *transformOpts
	var lookupMode string
	switch mode {
	case "public":
		lookupMode = "public"
	case "authenticated":
		lookupMode = "authenticated"
	case "sign":
		tok := r.URL.Query().Get("token")
		if tok == "" {
			writeError(w, badRequest("Missing token"))
			return
		}
		claims, err := verifyToken(p, tok, kindDownload, bucket, name)
		if err != nil {
			writeError(w, err)
			return
		}
		lookupMode = "signed"
		// The options are in the token: a signed URL cannot be turned into another size.
		if claims.Transform == "" {
			writeError(w, badRequest("This signed URL has no image transform: use /object/sign"))
			return
		}
		q, _ := url.ParseQuery(claims.Transform)
		o, perr := parseTransform(q)
		if perr != nil {
			writeError(w, perr)
			return
		}
		opts = o
	default:
		writeError(w, newErr(http.StatusNotFound, "not_found", "Route not found"))
		return
	}
	if opts == nil {
		o, perr := parseTransform(r.URL.Query())
		if perr != nil {
			writeError(w, perr)
			return
		}
		if o == nil {
			writeError(w, badRequest("Give a width, a height or both"))
			return
		}
		opts = o
	}
	obj, err := h.lookup(r, p, lookupMode, bucket, name, nil)
	if err != nil {
		writeError(w, err)
		return
	}
	f, err := h.svc.openFile(p.Ref, obj)
	if err != nil {
		writeError(w, err)
		return
	}
	defer f.Close()

	m := obj.meta()
	etag := `"` + shortHash(m.ETag+"|"+opts.encode()) + `"`
	if r.Header.Get("If-None-Match") == etag {
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusNotModified)
		return
	}
	// Take a slot before reading the source: waiting requests must not each hold 25 MiB.
	select {
	case renderSem <- struct{}{}:
		defer func() { <-renderSem }()
	case <-time.After(15 * time.Second):
		w.Header().Set("Retry-After", "5")
		writeError(w, newErr(http.StatusTooManyRequests, "SlowDown", "Too many image transforms at the moment, try again"))
		return
	case <-r.Context().Done():
		return
	}
	src, rerr := io.ReadAll(io.LimitReader(f, maxRenderSource+1))
	if rerr != nil {
		writeError(w, rerr)
		return
	}
	if len(src) > maxRenderSource {
		writeError(w, newErr(http.StatusUnprocessableEntity, "InvalidRequest", "The image is too large to transform (limit 25 MiB)"))
		return
	}
	out, ct, terr := transformImage(r.Context(), src, *opts)
	if terr != nil {
		writeError(w, terr)
		return
	}
	hd := w.Header()
	hd.Set("Content-Type", ct)
	if m.CacheControl != "" {
		hd.Set("Cache-Control", m.CacheControl)
	} else {
		hd.Set("Cache-Control", "max-age=3600")
	}
	hd.Set("ETag", etag)
	hd.Set("X-Content-Type-Options", "nosniff")
	if q := r.URL.Query(); q.Has("download") {
		fn := q.Get("download")
		if fn == "" || fn == "true" {
			fn = path.Base(obj.Name)
		}
		hd.Set("Content-Disposition", `attachment; filename="`+strings.ReplaceAll(fn, `"`, "")+`"`)
	}
	mod := time.Now()
	if obj.UpdatedAt != nil {
		mod = *obj.UpdatedAt
	}
	http.ServeContent(w, r, "", mod, bytes.NewReader(out))
}

func shortHash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:10])
}

// transformImage decodes, resizes and encodes. It returns the bytes and the content type.
func transformImage(ctx context.Context, src []byte, o transformOpts) ([]byte, string, *apiError) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(src))
	if err != nil {
		return nil, "", badRequest("This object is not an image that can be transformed (JPEG, PNG, GIF and WebP are supported)")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > maxRenderPixels {
		return nil, "", newErr(http.StatusUnprocessableEntity, "InvalidRequest", "The image has too many pixels to transform (limit 25 megapixels)")
	}
	img, _, err := image.Decode(bytes.NewReader(src))
	if err != nil {
		return nil, "", badRequest("The image is damaged")
	}
	if format == "jpeg" {
		img = orient(img, jpegOrientation(src))
	}
	if ctx.Err() != nil {
		return nil, "", newErr(http.StatusRequestTimeout, "Timeout", "Request cancelled")
	}
	out := resizeImage(img, o)
	var buf bytes.Buffer
	var ct string
	switch format {
	case "jpeg":
		ct = "image/jpeg"
		err = jpeg.Encode(&buf, out, &jpeg.Options{Quality: o.Quality})
	case "gif":
		ct = "image/gif"
		err = gif.Encode(&buf, out, nil)
	default: // png, webp
		ct = "image/png"
		err = (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&buf, out)
	}
	if err != nil {
		return nil, "", newErr(http.StatusInternalServerError, "InternalError", "Could not encode the image")
	}
	return buf.Bytes(), ct, nil
}

// resizeImage applies width, height and the resize mode. It never makes an image larger.
func resizeImage(src image.Image, o transformOpts) image.Image {
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	w, h := o.Width, o.Height
	if w == 0 {
		w = max(1, sw*h/sh)
	}
	if h == 0 {
		h = max(1, sh*w/sw)
	}
	mode := o.Resize
	if o.Width == 0 || o.Height == 0 {
		mode = "contain"
	}
	var dw, dh int // size of the scaled image
	var crop image.Rectangle
	switch mode {
	case "fill": // exactly w x h, the aspect ratio is not kept
		dw, dh = min(w, sw), min(h, sh)
	case "contain": // fits inside w x h
		s := min(float64(w)/float64(sw), float64(h)/float64(sh), 1)
		dw, dh = max(1, int(float64(sw)*s+0.5)), max(1, int(float64(sh)*s+0.5))
	default: // cover: fills w x h, the rest is cut off the centre
		s := min(max(float64(w)/float64(sw), float64(h)/float64(sh)), 1)
		dw, dh = max(1, int(float64(sw)*s+0.5)), max(1, int(float64(sh)*s+0.5))
		cw, ch := min(w, dw), min(h, dh)
		x, y := (dw-cw)/2, (dh-ch)/2
		crop = image.Rect(x, y, x+cw, y+ch)
	}
	if dw == sw && dh == sh && crop.Empty() {
		return src
	}
	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Over, nil)
	if !crop.Empty() {
		return dst.SubImage(crop)
	}
	return dst
}

// jpegOrientation reads the EXIF orientation (1-8) of a JPEG, or 1.
func jpegOrientation(b []byte) int {
	if len(b) < 4 || b[0] != 0xFF || b[1] != 0xD8 {
		return 1
	}
	i := 2
	for i+4 <= len(b) && b[i] == 0xFF {
		marker := b[i+1]
		if marker == 0xDA || marker == 0xD9 {
			break
		}
		n := int(b[i+2])<<8 | int(b[i+3])
		if n < 2 || i+2+n > len(b) {
			break
		}
		if marker == 0xE1 && n >= 16 && string(b[i+4:i+10]) == "Exif\x00\x00" {
			t := b[i+10 : i+2+n]
			var u16 func([]byte) int
			var u32 func([]byte) int
			switch string(t[:2]) {
			case "II":
				u16 = func(x []byte) int { return int(x[0]) | int(x[1])<<8 }
				u32 = func(x []byte) int { return int(x[0]) | int(x[1])<<8 | int(x[2])<<16 | int(x[3])<<24 }
			case "MM":
				u16 = func(x []byte) int { return int(x[0])<<8 | int(x[1]) }
				u32 = func(x []byte) int { return int(x[0])<<24 | int(x[1])<<16 | int(x[2])<<8 | int(x[3]) }
			default:
				return 1
			}
			if len(t) < 8 {
				return 1
			}
			ifd := u32(t[4:8])
			if ifd < 8 || ifd+2 > len(t) {
				return 1
			}
			count := u16(t[ifd : ifd+2])
			for k := 0; k < count; k++ {
				e := ifd + 2 + k*12
				if e+12 > len(t) {
					break
				}
				if u16(t[e:e+2]) == 0x0112 {
					if v := u16(t[e+8 : e+10]); v >= 1 && v <= 8 {
						return v
					}
				}
			}
			return 1
		}
		i += 2 + n
	}
	return 1
}

// orient rotates and flips an image the way its EXIF orientation says.
func orient(img image.Image, o int) image.Image {
	if o <= 1 || o > 8 {
		return img
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	swap := o >= 5
	var dst *image.NRGBA
	if swap {
		dst = image.NewNRGBA(image.Rect(0, 0, h, w))
	} else {
		dst = image.NewNRGBA(image.Rect(0, 0, w, h))
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var dx, dy int
			switch o {
			case 2:
				dx, dy = w-1-x, y
			case 3:
				dx, dy = w-1-x, h-1-y
			case 4:
				dx, dy = x, h-1-y
			case 5:
				dx, dy = y, x
			case 6:
				dx, dy = h-1-y, x
			case 7:
				dx, dy = h-1-y, w-1-x
			case 8:
				dx, dy = y, w-1-x
			}
			dst.Set(dx, dy, color.NRGBAModel.Convert(img.At(b.Min.X+x, b.Min.Y+y)))
		}
	}
	return dst
}
