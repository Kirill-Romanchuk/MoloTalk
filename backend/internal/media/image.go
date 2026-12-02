package media

import (
	"bytes"
	"image"
	_ "image/jpeg" // register JPEG decoding
	"image/png"

	"golang.org/x/image/draw"
)

func thumbnail(data []byte, contentType string) ([]byte, error) {
	const maxSide, maxPixels, previewSide = 8192, 16_777_216, 256
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || "image/"+format != contentType || config.Width <= 0 || config.Height <= 0 ||
		config.Width > maxSide || config.Height > maxSide || config.Width*config.Height > maxPixels {
		return nil, ErrInvalid
	}
	source, _, err := image.Decode(bytes.NewReader(data))
	if err != nil || source.Bounds().Dx() != config.Width || source.Bounds().Dy() != config.Height {
		return nil, ErrInvalid
	}
	width, height := config.Width, config.Height
	if longest := max(width, height); longest > previewSide {
		width, height = max(1, width*previewSide/longest), max(1, height*previewSide/longest)
	}
	preview := image.NewNRGBA(image.Rect(0, 0, width, height))
	draw.ApproxBiLinear.Scale(preview, preview.Bounds(), source, source.Bounds(), draw.Src, nil)
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, preview); err != nil {
		return nil, ErrUnavailable
	}
	return encoded.Bytes(), nil
}
