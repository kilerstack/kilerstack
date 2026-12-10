package storage

import (
	"bytes"
	"context"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/url"
	"testing"
)

func testPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.NRGBA{uint8(x * 255 / w), uint8(y * 255 / h), 128, 255})
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func dims(t *testing.T, b []byte) (int, int, string) {
	t.Helper()
	c, f, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return c.Width, c.Height, f
}

func TestParseTransform(t *testing.T) {
	o, err := parseTransform(url.Values{"width": {"100"}})
	if err != nil || o.Width != 100 || o.Resize != "cover" || o.Quality != 80 {
		t.Fatalf("%+v %v", o, err)
	}
	if o, err := parseTransform(url.Values{}); o != nil || err != nil {
		t.Fatal("no options: nil, nil")
	}
	for _, q := range []url.Values{
		{"width": {"0"}}, {"width": {"99999"}}, {"width": {"abc"}}, {"resize": {"zoom"}, "width": {"10"}},
		{"quality": {"5"}, "width": {"10"}}, {"format": {"gif"}, "width": {"10"}}, {"quality": {"50"}},
	} {
		if _, err := parseTransform(q); err == nil {
			t.Errorf("%v must be refused", q)
		}
	}
	for _, f := range []string{"origin", "webp", "avif"} {
		if _, err := parseTransform(url.Values{"format": {f}, "width": {"10"}}); err != nil {
			t.Errorf("format %s must be accepted: %v", f, err)
		}
	}
	got := transformOpts{Width: 10, Resize: "contain", Quality: 70}.encode()
	q, _ := url.ParseQuery(got)
	if o2, err := parseTransform(q); err != nil || o2.Width != 10 || o2.Resize != "contain" || o2.Quality != 70 {
		t.Fatalf("encode must round trip: %q %+v %v", got, o2, err)
	}
}

func TestTransformSizes(t *testing.T) {
	src := testPNG(t, 400, 200)
	cases := []struct {
		o      transformOpts
		w, h   int
		format string
	}{
		{transformOpts{Width: 100, Resize: "cover", Quality: 80}, 100, 50, "png"},               // one side: aspect kept
		{transformOpts{Height: 100, Resize: "cover", Quality: 80}, 200, 100, "png"},             //
		{transformOpts{Width: 100, Height: 100, Resize: "cover", Quality: 80}, 100, 100, "png"}, // cut to a square
		{transformOpts{Width: 100, Height: 100, Resize: "contain", Quality: 80}, 100, 50, "png"},
		{transformOpts{Width: 100, Height: 100, Resize: "fill", Quality: 80}, 100, 100, "png"},
		{transformOpts{Width: 800, Resize: "cover", Quality: 80}, 400, 200, "png"},                // never larger
		{transformOpts{Width: 800, Height: 800, Resize: "contain", Quality: 80}, 400, 200, "png"}, //
	}
	for _, c := range cases {
		out, ct, err := transformImage(context.Background(), src, c.o)
		if err != nil {
			t.Fatalf("%+v: %v", c.o, err)
		}
		w, h, f := dims(t, out)
		if w != c.w || h != c.h || f != c.format || ct != "image/png" {
			t.Errorf("%+v: got %dx%d %s %s, want %dx%d %s", c.o, w, h, f, ct, c.w, c.h, c.format)
		}
	}
}

func TestTransformKeepsJPEG(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 300, 100))
	var b bytes.Buffer
	jpeg.Encode(&b, img, nil)
	out, ct, err := transformImage(context.Background(), b.Bytes(), transformOpts{Width: 150, Resize: "cover", Quality: 60})
	if err != nil || ct != "image/jpeg" {
		t.Fatalf("%v %s", err, ct)
	}
	if w, h, f := dims(t, out); w != 150 || h != 50 || f != "jpeg" {
		t.Fatalf("%dx%d %s", w, h, f)
	}
}

func TestTransformRefusesNonImagesAndHugeImages(t *testing.T) {
	if _, _, err := transformImage(context.Background(), []byte("<svg></svg>"), transformOpts{Width: 10, Resize: "cover", Quality: 80}); err == nil || err.Status != 400 {
		t.Fatalf("a non-image must be a 400, got %v", err)
	}
	// A PNG header that claims 10000 x 10000 pixels (100 megapixels) is refused before it is decoded.
	big := testPNG(t, 4, 4)
	binary.BigEndian.PutUint32(big[16:20], 10000)
	binary.BigEndian.PutUint32(big[20:24], 10000)
	binary.BigEndian.PutUint32(big[29:33], crc32.ChecksumIEEE(big[12:29])) // the IHDR checksum
	if _, _, err := transformImage(context.Background(), big, transformOpts{Width: 10, Resize: "cover", Quality: 80}); err == nil || err.Status != 422 {
		t.Fatalf("too many pixels must be a 422, got %v", err)
	}
}

// exifJPEG builds a JPEG whose EXIF orientation is o.
func exifJPEG(t *testing.T, w, h, o int) []byte {
	t.Helper()
	var plain bytes.Buffer
	if err := jpeg.Encode(&plain, image.NewRGBA(image.Rect(0, 0, w, h)), nil); err != nil {
		t.Fatal(err)
	}
	// TIFF header (big endian), one IFD entry: orientation.
	tiff := []byte{'M', 'M', 0, 42, 0, 0, 0, 8, 0, 1, 0x01, 0x12, 0, 3, 0, 0, 0, 1, 0, byte(o), 0, 0, 0, 0, 0, 0}
	seg := append([]byte("Exif\x00\x00"), tiff...)
	app1 := []byte{0xFF, 0xE1, byte((len(seg) + 2) >> 8), byte(len(seg) + 2)}
	app1 = append(app1, seg...)
	b := plain.Bytes()
	return append(append(append([]byte{}, b[:2]...), app1...), b[2:]...)
}

func TestEXIFOrientation(t *testing.T) {
	for o := 1; o <= 8; o++ {
		b := exifJPEG(t, 120, 60, o)
		if got := jpegOrientation(b); got != o {
			t.Fatalf("orientation %d read as %d", o, got)
		}
		out, _, err := transformImage(context.Background(), b, transformOpts{Width: 2000, Height: 2000, Resize: "contain", Quality: 80})
		if err != nil {
			t.Fatal(err)
		}
		w, h, _ := dims(t, out)
		if o >= 5 && (w != 60 || h != 120) || o < 5 && (w != 120 || h != 60) {
			t.Errorf("orientation %d gives %dx%d", o, w, h)
		}
	}
	if jpegOrientation([]byte("not a jpeg")) != 1 {
		t.Fatal("garbage reads as 1")
	}
}
