package main

import (
	"encoding/base64"
	"image"
	"image/png"
	"strings"
	"testing"
)

func TestIconDataURLScalesLongestSideTo64(t *testing.T) {
	for _, test := range []struct{ w, h, wantW, wantH int }{
		{200, 100, 64, 32},
		{100, 400, 16, 64},
		{8, 8, 64, 64},
		{1000, 1, 64, 1},
	} {
		url, err := iconDataURL(image.NewRGBA(image.Rect(0, 0, test.w, test.h)))
		if err != nil {
			t.Fatal(err)
		}
		raw, ok := strings.CutPrefix(url, "data:image/png;base64,")
		if !ok {
			t.Fatalf("%dx%d: unexpected prefix %.30s", test.w, test.h, url)
		}
		data, err := base64.StdEncoding.DecodeString(raw)
		if err != nil {
			t.Fatal(err)
		}
		got, err := png.DecodeConfig(strings.NewReader(string(data)))
		if err != nil || got.Width != test.wantW || got.Height != test.wantH {
			t.Fatalf("%dx%d: got %dx%d (%v), want %dx%d", test.w, test.h, got.Width, got.Height, err, test.wantW, test.wantH)
		}
	}
}
