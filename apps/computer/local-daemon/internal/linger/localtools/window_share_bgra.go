package localtools

import (
	"errors"
	"image"
)

const maxWindowCaptureDim = 8192

func bgraBufferToRGBA(buf []byte, width, height int) (*image.RGBA, error) {
	if width <= 0 || height <= 0 || width > maxWindowCaptureDim || height > maxWindowCaptureDim {
		return nil, errors.New("invalid window capture dimensions")
	}
	needed := width * height * 4
	if len(buf) < needed {
		return nil, errors.New("truncated window capture buffer")
	}
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	dst := img.Pix
	for i := 0; i < needed; i += 4 {
		dst[i] = buf[i+2]
		dst[i+1] = buf[i+1]
		dst[i+2] = buf[i]
		dst[i+3] = 0xff
	}
	return img, nil
}
