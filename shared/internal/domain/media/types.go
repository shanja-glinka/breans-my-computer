package media

import (
	"path"
	"strings"
)

// Kind separates images, which get server-side variants, from documents,
// which get a type icon.
type Kind string

// File kinds.
const (
	KindImage    Kind = "image"
	KindDocument Kind = "document"
)

// Icon names the pictogram a client shows for a file whose preview is not
// an image: one value per document family plus "image" for every image.
type Icon string

// Icons of the allowed types.
const (
	IconImage   Icon = "image"
	IconPDF     Icon = "pdf"
	IconDoc     Icon = "doc"
	IconSheet   Icon = "sheet"
	IconSlides  Icon = "slides"
	IconText    Icon = "text"
	IconArchive Icon = "archive"
	IconFile    Icon = "file"
)

// Type is one allowed content type: its canonical MIME, kind, icon, the
// extension used for the stored original and whether the server builds
// image variants for it.
type Type struct {
	MIME      string
	Kind      Kind
	Icon      Icon
	Extension string
	// Variants reports that a cover and a thumbnail are built (D-44). HEIC
	// is stored as original only because the server cannot decode it.
	Variants bool
}

// MIME types of the allowed list; the catalogue in [Types] is the single
// source of what is accepted (D-44).
const (
	MIMEJPEG      = "image/jpeg"
	MIMEPNG       = "image/png"
	MIMEWebP      = "image/webp"
	MIMEGIF       = "image/gif"
	MIMEHEIC      = "image/heic"
	MIMEText      = "text/plain"
	MIMEMarkdown  = "text/markdown"
	MIMEPDF       = "application/pdf"
	MIMEDocx      = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	MIMEXlsx      = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	MIMEPptx      = "application/vnd.openxmlformats-officedocument.presentationml.presentation"
	MIMECSV       = "text/csv"
	MIMEZip       = "application/zip"
	MIMEMP3       = "audio/mpeg"
	MIMEWAV       = "audio/wav"
	MIMEOgg       = "audio/ogg"
	MIMEFLAC      = "audio/flac"
	MIMEM4A       = "audio/mp4"
	MIMEMP4       = "video/mp4"
	MIMEQuickTime = "video/quicktime"
	MIMEWebM      = "video/webm"
)

// MIME types of the files an agent made for its owner that the list of D-44 does
// not hold (D-221 item 5): documents a browser would run, and everything the
// content does not name. They are never served inline and never become images.
const (
	MIMEHTML = "text/html"
	MIMESVG  = "image/svg+xml"
	MIMEXML  = "application/xml"
	MIMEFile = "application/octet-stream"
)

// VariantMIME is the content type of every cover and thumbnail the server
// builds; JPEG keeps the variants small and universally decodable.
const VariantMIME = MIMEJPEG

// Types returns the allowed list (D-44). It is the only place that names
// accepted types, icons and extensions; callers must not keep a second
// list. The slice is freshly allocated on every call.
func Types() []Type {
	return []Type{
		{MIME: MIMEJPEG, Kind: KindImage, Icon: IconImage, Extension: "jpg", Variants: true},
		{MIME: MIMEPNG, Kind: KindImage, Icon: IconImage, Extension: "png", Variants: true},
		{MIME: MIMEWebP, Kind: KindImage, Icon: IconImage, Extension: "webp", Variants: true},
		{MIME: MIMEGIF, Kind: KindImage, Icon: IconImage, Extension: "gif", Variants: true},
		{MIME: MIMEHEIC, Kind: KindImage, Icon: IconImage, Extension: "heic"},
		{MIME: MIMEText, Kind: KindDocument, Icon: IconText, Extension: "txt"},
		{MIME: MIMEMarkdown, Kind: KindDocument, Icon: IconText, Extension: "md"},
		{MIME: MIMEPDF, Kind: KindDocument, Icon: IconPDF, Extension: "pdf"},
		{MIME: MIMEDocx, Kind: KindDocument, Icon: IconDoc, Extension: "docx"},
		{MIME: MIMEXlsx, Kind: KindDocument, Icon: IconSheet, Extension: "xlsx"},
		{MIME: MIMEPptx, Kind: KindDocument, Icon: IconSlides, Extension: "pptx"},
		{MIME: MIMECSV, Kind: KindDocument, Icon: IconText, Extension: "csv"},
		{MIME: MIMEZip, Kind: KindDocument, Icon: IconArchive, Extension: "zip"},
		{MIME: MIMEMP3, Kind: KindDocument, Icon: IconFile, Extension: "mp3"},
		{MIME: MIMEWAV, Kind: KindDocument, Icon: IconFile, Extension: "wav"},
		{MIME: MIMEOgg, Kind: KindDocument, Icon: IconFile, Extension: "ogg"},
		{MIME: MIMEFLAC, Kind: KindDocument, Icon: IconFile, Extension: "flac"},
		{MIME: MIMEM4A, Kind: KindDocument, Icon: IconFile, Extension: "m4a"},
		{MIME: MIMEMP4, Kind: KindDocument, Icon: IconFile, Extension: "mp4"},
		{MIME: MIMEQuickTime, Kind: KindDocument, Icon: IconFile, Extension: "mov"},
		{MIME: MIMEWebM, Kind: KindDocument, Icon: IconFile, Extension: "webm"},
	}
}

// TypeOf returns the allowed type with the given canonical MIME: the list of
// D-44, which people's uploads, threads and pictures are held to.
func TypeOf(mime string) (Type, bool) {
	for _, t := range Types() {
		if t.MIME == mime {
			return t, true
		}
	}
	return Type{}, false
}

// agentFileTypes are the types only a file an agent made for its owner may have (D-221 item 5): documents without variants.
func agentFileTypes() []Type {
	return []Type{
		{MIME: MIMEHTML, Kind: KindDocument, Icon: IconText, Extension: "html"},
		{MIME: MIMESVG, Kind: KindDocument, Icon: IconFile, Extension: "svg"},
		{MIME: MIMEXML, Kind: KindDocument, Icon: IconText, Extension: "xml"},
		{MIME: MIMEFile, Kind: KindDocument, Icon: IconFile, Extension: "bin"},
	}
}

// StoredTypeOf returns the type with the given canonical MIME among everything a
// stored file may have: the list of D-44 and the types of an agent's file. Which
// of the two a new file is held to is decided where its type is resolved
// ([Resolve] or [ResolveAgentFile]).
func StoredTypeOf(mime string) (Type, bool) {
	if t, ok := TypeOf(mime); ok {
		return t, true
	}
	for _, t := range agentFileTypes() {
		if t.MIME == mime {
			return t, true
		}
	}
	return Type{}, false
}

// ResolveAgentFile is [Resolve] for a file an agent made for the owner of a
// personal conversation or of a Work (D-221 item 5): nothing is refused. The
// content still decides. A text whose name or content says HTML, SVG or XML
// takes that type, so that it is only ever downloaded; a content the list of
// D-44 names keeps that type; everything else is [MIMEFile]. Only the service
// paths that publish an agent's file may call it.
func ResolveAgentFile(sniffed, fileName string) Type {
	base, _, _ := strings.Cut(sniffed, ";")
	base = strings.ToLower(strings.TrimSpace(base))
	mime := MIMEFile
	if base == MIMEText || base == MIMEHTML || base == "text/xml" {
		switch strings.ToLower(strings.TrimPrefix(path.Ext(path.Base(strings.ReplaceAll(fileName, "\\", "/"))), ".")) {
		case "html", "htm", "xhtml":
			mime = MIMEHTML
		case "svg":
			mime = MIMESVG
		case "xml":
			mime = MIMEXML
		default:
			switch base {
			case MIMEHTML:
				mime = MIMEHTML
			case "text/xml":
				mime = MIMEXML
			}
		}
	}
	if mime == MIMEFile {
		if t, err := Resolve(sniffed, fileName); err == nil {
			return t
		}
	}
	t, _ := StoredTypeOf(mime)
	return t
}

// Resolve turns what the server sniffed from the content and the client's
// file name into an allowed [Type]. The sniffed value decides; the file
// extension only disambiguates containers that sniffing cannot tell apart:
// an OOXML document and an archive are both "application/zip", and
// Markdown, CSV and plain text are all "text/plain". The client's declared
// content type is never consulted. It returns [ErrUnsupportedType] for
// anything outside the list.
func Resolve(sniffed, fileName string) (Type, error) {
	base, _, _ := strings.Cut(sniffed, ";")
	base = strings.ToLower(strings.TrimSpace(base))
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(path.Base(strings.ReplaceAll(fileName, "\\", "/"))), "."))
	mime := base
	switch base {
	case MIMEZip:
		switch ext {
		case "docx":
			mime = MIMEDocx
		case "xlsx":
			mime = MIMEXlsx
		case "pptx":
			mime = MIMEPptx
		}
	case MIMEText:
		switch ext {
		case "md", "markdown":
			mime = MIMEMarkdown
		case "csv":
			mime = MIMECSV
		}
	case "image/jpg":
		mime = MIMEJPEG
	case "image/heif":
		mime = MIMEHEIC
	case "audio/wave":
		mime = MIMEWAV
	case "application/ogg":
		mime = MIMEOgg
	case MIMEMP4:
		if ext == "m4a" {
			mime = MIMEM4A
		}
	}
	t, ok := TypeOf(mime)
	if !ok {
		return Type{}, ErrUnsupportedType
	}
	return t, nil
}
