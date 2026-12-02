package media

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"io"
	"path"
	"strconv"
	"strings"
)

func messageContentType(filename string) string {
	switch strings.ToLower(path.Ext(filename)) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	case ".gif":
		return "image/gif"
	case ".pdf":
		return "application/pdf"
	case ".docx":
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	default:
		return ""
	}
}

func verifyFile(data []byte, contentType string) ([]byte, error) {
	switch {
	case strings.HasPrefix(contentType, "image/"):
		return thumbnail(data, contentType)
	case contentType == "application/pdf" && validPDF(data):
		return nil, nil
	case contentType == messageContentType("document.docx") && validDOCX(data):
		return nil, nil
	default:
		return nil, ErrInvalid
	}
}

func validPDF(data []byte) bool {
	if len(data) < 12 || !bytes.HasPrefix(data, []byte("%PDF-")) ||
		(data[5] != '1' && data[5] != '2') || data[6] != '.' || data[7] < '0' || data[7] > '9' {
		return false
	}
	body, ok := bytes.CutSuffix(bytes.TrimSpace(data), []byte("%%EOF"))
	if !ok {
		return false
	}
	marker := bytes.LastIndex(body, []byte("startxref"))
	if marker < 0 {
		return false
	}
	offset, err := strconv.Atoi(string(bytes.TrimSpace(body[marker+len("startxref"):])))
	if err != nil || offset < 8 || offset >= marker {
		return false
	}
	xref := body[offset:marker]
	if bytes.HasPrefix(xref, []byte("xref")) {
		return bytes.Contains(xref, []byte("trailer"))
	}
	// PDF 1.5+ can use a cross-reference stream object.
	header, _, ok := bytes.Cut(xref, []byte("stream"))
	return ok && bytes.Contains(header, []byte(" obj")) && bytes.Contains(header, []byte("/XRef"))
}

func validDOCX(data []byte) bool {
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(archive.File) > 10_000 {
		return false
	}
	var manifest, document *zip.File
	for _, file := range archive.File {
		switch file.Name {
		case "[Content_Types].xml":
			if manifest != nil {
				return false
			}
			manifest = file
		case "word/document.xml":
			if document != nil {
				return false
			}
			document = file
		}
	}
	const wordType = "application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"
	hasWordType := false
	if !validXMLPart(manifest, 1<<20, xml.Name{
		Space: "http://schemas.openxmlformats.org/package/2006/content-types", Local: "Types",
	}, func(element xml.StartElement) {
		if element.Name.Local != "Override" {
			return
		}
		var part, kind string
		for _, attribute := range element.Attr {
			switch attribute.Name.Local {
			case "PartName":
				part = attribute.Value
			case "ContentType":
				kind = attribute.Value
			}
		}
		hasWordType = hasWordType || part == "/word/document.xml" && kind == wordType
	}) || !hasWordType {
		return false
	}
	const wordNamespace = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"
	const strictWordNamespace = "http://purl.oclc.org/ooxml/wordprocessingml/main"
	return validXMLPart(document, 64<<20, xml.Name{Space: wordNamespace, Local: "document"}, nil) ||
		validXMLPart(document, 64<<20, xml.Name{Space: strictWordNamespace, Local: "document"}, nil)
}

func validXMLPart(file *zip.File, maximum int64, root xml.Name, inspect func(xml.StartElement)) bool {
	if file == nil || file.UncompressedSize64 > uint64(maximum) {
		return false
	}
	source, err := file.Open()
	if err != nil {
		return false
	}
	defer source.Close()
	bounded := &io.LimitedReader{R: source, N: maximum + 1}
	decoder := xml.NewDecoder(bounded)
	foundRoot, depth := false, 0
	for {
		token, err := decoder.Token()
		if err != nil {
			return err == io.EOF && foundRoot && depth == 0 && bounded.N > 0
		}
		switch element := token.(type) {
		case xml.StartElement:
			if depth == 0 {
				if foundRoot || element.Name != root {
					return false
				}
				foundRoot = true
			}
			depth++
			if inspect != nil {
				inspect(element)
			}
		case xml.EndElement:
			depth--
		}
	}
}
