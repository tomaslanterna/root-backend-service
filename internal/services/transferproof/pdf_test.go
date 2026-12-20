package transferproof

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
	"time"
	"unicode/utf16"

	"root-backend-service/internal/core/domain"
)

// pdfOptions arma un PDF mínimo con lo que importa para la heurística.
type pdfOptions struct {
	info       string // contenido del Info dict
	xmp        string // XMP sin comprimir
	xmpFlate   string // XMP comprimido con FlateDecode
	linearized bool
	updates    int // guardados incrementales agregados al final
}

func buildPDF(o pdfOptions) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n%\xe2\xe3\xcf\xd3\n")
	if o.linearized {
		b.WriteString("1 0 obj\n<< /Linearized 1 /L 1000 /N 1 >>\nendobj\n")
	}
	b.WriteString("2 0 obj\n<< /Type /Catalog /Pages 3 0 R >>\nendobj\n")
	b.WriteString("3 0 obj\n<< /Type /Pages /Kids [] /Count 0 >>\nendobj\n")
	if o.info != "" {
		b.WriteString("4 0 obj\n<< " + o.info + " >>\nendobj\n")
	}
	if o.xmp != "" {
		fmt.Fprintf(&b, "5 0 obj\n<< /Type /Metadata /Subtype /XML /Length %d >>\nstream\n%s\nendstream\nendobj\n", len(o.xmp), o.xmp)
	}
	if o.xmpFlate != "" {
		var z bytes.Buffer
		w := zlib.NewWriter(&z)
		w.Write([]byte(o.xmpFlate))
		w.Close()
		fmt.Fprintf(&b, "6 0 obj\n<< /Type /Metadata /Subtype /XML /Filter /FlateDecode /Length %d >>\nstream\n", z.Len())
		b.Write(z.Bytes())
		b.WriteString("\nendstream\nendobj\n")
	}
	if o.linearized {
		b.WriteString("trailer\n<< /Root 2 0 R >>\n%%EOF\n")
	}
	b.WriteString("xref\n0 1\n0000000000 65535 f \ntrailer\n<< /Root 2 0 R /Info 4 0 R >>\nstartxref\n0\n%%EOF\n")
	for i := 0; i < o.updates; i++ {
		b.WriteString("7 0 obj\n<< /Annot 1 >>\nendobj\ntrailer\n<< /Prev 0 >>\nstartxref\n0\n%%EOF\n")
	}
	return b.Bytes()
}

func utf16Hex(s string) string {
	units := utf16.Encode([]rune(s))
	raw := []byte{0xFE, 0xFF}
	for _, u := range units {
		raw = append(raw, byte(u>>8), byte(u))
	}
	return "<" + hex.EncodeToString(raw) + ">"
}

func xmpPacket(fields string) string {
	return `<?xpacket begin="" id="W5M0MpCehiHzreSzNTczkc9d"?><x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF><rdf:Description rdf:about="" ` +
		`xmlns:pdf="http://ns.adobe.com/pdf/1.3/" xmlns:xmp="http://ns.adobe.com/xap/1.0/">` + fields +
		`</rdf:Description></rdf:RDF></x:xmpmeta><?xpacket end="w"?>`
}

func TestCheckerPDF(t *testing.T) {
	const generated = "/Producer (iText 7.1.16 \\(c\\) iText Group NV) /Creator (RedTickets) /CreationDate (D:20261218200000-03'00') /ModDate (D:20261218200001-03'00')"
	cases := []struct {
		name   string
		opts   pdfOptions
		edited bool
	}{
		{name: "generado por la ticketera", opts: pdfOptions{info: generated}},
		{name: "sin metadatos", opts: pdfOptions{}},
		{name: "wkhtmltopdf", opts: pdfOptions{info: "/Creator (wkhtmltopdf 0.12.6) /Producer (Qt 4.8.7)"}},
		{name: "Acrobat Distiller", opts: pdfOptions{info: "/Producer (Acrobat Distiller 23.0 \\(Windows\\))"}},
		{name: "Adobe PDF Library (InDesign)", opts: pdfOptions{info: "/Producer (Adobe PDF Library 17.0) /Creator (Adobe InDesign 19.0)"}},
		{name: "linealizado con dos %%EOF", opts: pdfOptions{info: generated, linearized: true}},
		// Como el comprobante real de RedTickets (19/12): iText y el fondo dibujado en Illustrator en un /CreatorInfo.
		{name: "RedTickets: iText con un /CreatorInfo de Illustrator", opts: pdfOptions{info: "/CreatorInfo<</Creator(Adobe Illustrator 26.0)/Subtype/Artwork>> " +
			"/Producer(iText\xae 5.5.9 \xa92000-2015 iText Group NV \\(AGPL-version\\))/CreationDate(D:20261127194850-03'00')/ModDate(D:20261127194850-03'00')"}},
		{name: "fechas iguales en el XMP", opts: pdfOptions{xmp: xmpPacket(
			`<xmp:CreateDate>2026-12-18T20:00:00-03:00</xmp:CreateDate><xmp:ModifyDate>2026-12-18T20:01:00-03:00</xmp:ModifyDate>`)}},

		{name: "iLovePDF", opts: pdfOptions{info: "/Producer (iLovePDF) /CreationDate (D:20261218200000Z)"}, edited: true},
		{name: "iLovePDF en hexadecimal UTF-16", opts: pdfOptions{info: "/Producer " + utf16Hex("iLovePDF")}, edited: true},
		{name: "Acrobat Pro", opts: pdfOptions{info: "/Producer (Adobe Acrobat Pro \\(64-bit\\) 24.1.20)"}, edited: true},
		{name: "Word", opts: pdfOptions{info: "/Creator (Microsoft\xae Word for Microsoft 365)"}, edited: true},
		{name: "imprimir como PDF en Windows", opts: pdfOptions{info: "/Producer (Microsoft: Print To PDF)"}, edited: true},
		{name: "imprimir desde Chrome", opts: pdfOptions{info: "/Producer (Skia/PDF m120) /Creator (Mozilla/5.0 Chrome/120.0)"}, edited: true},
		{name: "Vista Previa de macOS", opts: pdfOptions{info: "/Producer (macOS Version 14.2 \\(Build 23C64\\) Quartz PDFContext) /Creator (Preview)"}, edited: true},
		{name: "Canva", opts: pdfOptions{info: "/Creator (Canva) /Producer (Canva)"}, edited: true},
		{name: "documento hecho en Illustrator", opts: pdfOptions{info: "/Creator (Adobe Illustrator 26.0) /Producer (Adobe PDF library 16.07)"}, edited: true},
		{name: "productor en el XMP", opts: pdfOptions{xmp: xmpPacket(`<pdf:Producer>Smallpdf.com</pdf:Producer>`)}, edited: true},
		{name: "creador en el XMP comprimido", opts: pdfOptions{xmpFlate: xmpPacket(`xmp:CreatorTool="PDFescape Online"`)}, edited: true},
		{name: "dos %%EOF (guardado incremental)", opts: pdfOptions{info: generated, updates: 1}, edited: true},
		{name: "linealizado y además guardado", opts: pdfOptions{info: generated, linearized: true, updates: 1}, edited: true},
		{name: "modificado una hora después", opts: pdfOptions{info: "/Producer (iText) /CreationDate (D:20261218200000-03'00') /ModDate (D:20261218210000-03'00')"}, edited: true},
		{name: "modificado al día siguiente según el XMP", opts: pdfOptions{xmp: xmpPacket(
			`<xmp:CreateDate>2026-12-18T20:00:00-03:00</xmp:CreateDate><xmp:ModifyDate>2026-12-19T10:00:00-03:00</xmp:ModifyDate>`)}, edited: true},
	}
	checker := NewChecker(Config{LookupTXT: fakeDNS(t)})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			format, contentType, err := checker.Check(context.Background(), buildPDF(tc.opts), "")
			if tc.edited {
				if domain.PublishErrorCode(err) != domain.PublishErrProofNotOriginal || !bytes.Contains([]byte(err.Error()), []byte("editado")) {
					t.Fatalf("tenía que rechazarse como editado: %v", err)
				}
				return
			}
			if err != nil || format != domain.TransferProofPDF || contentType != "application/pdf" {
				t.Fatalf("format = %q, tipo = %q, err = %v", format, contentType, err)
			}
		})
	}
}

func TestReadPDFFacts(t *testing.T) {
	f := readPDFFacts(buildPDF(pdfOptions{info: "/Producer (Mi \\(raro\\) \\101 productor) /CreationDate (D:2026121820-03'00')"}))
	if len(f.Producers) != 1 || f.Producers[0] != "Mi (raro) A productor" {
		t.Fatalf("productores = %q", f.Producers)
	}
	want := time.Date(2026, 12, 18, 23, 0, 0, 0, time.UTC)
	if len(f.DatePairs) == 0 || !f.DatePairs[0][0].Equal(want) {
		t.Fatalf("fechas = %v, se esperaba %v", f.DatePairs, want)
	}
	if f.EOFCount != 1 || f.Linearized {
		t.Fatalf("EOF = %d, linealizado = %v", f.EOFCount, f.Linearized)
	}
}

type testImages struct{ jpg, png, webp, heic []byte }

func sampleImages(t *testing.T) testImages {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(1, 1, color.White)
	var jpg, pngBuf bytes.Buffer
	if err := jpeg.Encode(&jpg, img, nil); err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	return testImages{
		jpg: jpg.Bytes(), png: pngBuf.Bytes(),
		webp: []byte("RIFF\x24\x00\x00\x00WEBPVP8 "),
		heic: append([]byte{0, 0, 0, 24}, []byte("ftypheic\x00\x00\x00\x00mif1heic")...),
	}
}

func TestCheckerRejectsImagesAndOtherFiles(t *testing.T) {
	imgs := sampleImages(t)
	checker := NewChecker(Config{LookupTXT: fakeDNS(t), ScreenshotTicketeras: []string{"entraste"}})
	for name, tc := range map[string]struct {
		data      []byte
		ticketera string
	}{
		"jpeg sin ticketera": {imgs.jpg, ""}, "jpeg de redtickets": {imgs.jpg, "redtickets"}, "png": {imgs.png, "tickantel"},
		"webp": {imgs.webp, ""}, "heic de entraste": {imgs.heic, "entraste"},
		"html": {[]byte("<html><body>Entrada</body></html>"), "entraste"}, "texto": {[]byte("hola"), ""}, "vacío": {nil, "entraste"},
	} {
		_, _, err := checker.Check(context.Background(), tc.data, tc.ticketera)
		if domain.PublishErrorCode(err) != domain.PublishErrProofNotOriginal || err.Error() != "Subí el PDF o el mail original de la ticketera: capturas y fotos no sirven" {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestCheckerAcceptsScreenshotOfScreenshotTicketera(t *testing.T) {
	imgs := sampleImages(t)
	checker := NewChecker(Config{LookupTXT: fakeDNS(t), ScreenshotTicketeras: []string{"entraste"}})
	for name, tc := range map[string]struct {
		data              []byte
		format, mediaType string
	}{
		"jpeg": {imgs.jpg, domain.TransferProofJPG, "image/jpeg"},
		"png":  {imgs.png, domain.TransferProofPNG, "image/png"},
		"webp": {imgs.webp, domain.TransferProofWEBP, "image/webp"},
	} {
		format, contentType, err := checker.Check(context.Background(), tc.data, "Entraste")
		if err != nil || format != tc.format || contentType != tc.mediaType {
			t.Errorf("%s: formato = %q, tipo = %q, err = %v", name, format, contentType, err)
		}
	}
	// Un PDF sigue pasando por la revisión con cualquier ticketera.
	if _, _, err := checker.Check(context.Background(), buildPDF(pdfOptions{info: "/Producer (iLovePDF)"}), "entraste"); domain.PublishErrorCode(err) != domain.PublishErrProofNotOriginal {
		t.Fatalf("PDF editado de entraste: err = %v", err)
	}
}
