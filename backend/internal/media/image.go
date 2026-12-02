package media

import (
	"bytes"
	"image"
	_ "image/gif"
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
	if err != nil || (format != "gif" && (source.Bounds().Dx() != config.Width || source.Bounds().Dy() != config.Height)) ||
		source.Bounds().Min.X < 0 || source.Bounds().Min.Y < 0 ||
		source.Bounds().Max.X > config.Width || source.Bounds().Max.Y > config.Height {
		return nil, ErrInvalid
	}
	width, height := source.Bounds().Dx(), source.Bounds().Dy()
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
