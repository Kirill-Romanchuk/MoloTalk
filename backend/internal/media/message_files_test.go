package media

import (
	"archive/zip"
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"testing"
)

func TestMessageFormatsRequireVerifiedBytes(t *testing.T) {
	var jpegFile, gifFile, pngFile, docxFile bytes.Buffer
	source := image.NewPaletted(image.Rect(0, 0, 4, 3), color.Palette{color.Black})
	if err := jpeg.Encode(&jpegFile, source, nil); err != nil {
		t.Fatal(err)
	}
	if err := gif.Encode(&gifFile, source, nil); err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(&pngFile, source); err != nil {
		t.Fatal(err)
	}
	archive := zip.NewWriter(&docxFile)
	for name, content := range map[string]string{
		"[Content_Types].xml": `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
		  <Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/>
		  </Types>`,
		"word/document.xml": `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body/></w:document>`,
	} {
		file, err := archive.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	pdf := []byte("%PDF-1.4\nxref\n0 1\n0000000000 65535 f \ntrailer\n<< /Size 1 >>\nstartxref\n9\n%%EOF\n")
	for _, tt := range []struct {
		name       string
		data       []byte
		hasPreview bool
	}{
		{"file.jpg", jpegFile.Bytes(), true}, {"file.JPEG", jpegFile.Bytes(), true},
		{"file.gif", gifFile.Bytes(), true}, {"file.png", pngFile.Bytes(), true},
		{"file.pdf", pdf, false}, {"file.docx", docxFile.Bytes(), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			contentType := messageContentType(tt.name)
			preview, err := verifyFile(tt.data, contentType)
			if err != nil || (len(preview) > 0) != tt.hasPreview {
				t.Fatalf("verified format %s: preview=%t error=%v", contentType, len(preview) > 0, err)
			}
			if _, err := verifyFile([]byte("not the indicated format"), contentType); err != ErrInvalid {
				t.Fatalf("wrong bytes: %v", err)
			}
		})
	}
	if _, err := verifyFile(gifFile.Bytes(), "image/png"); err != ErrInvalid {
		t.Fatalf("GIF accepted as PNG: %v", err)
	}
}
