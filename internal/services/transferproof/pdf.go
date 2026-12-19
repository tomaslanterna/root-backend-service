package transferproof

import (
	"bytes"
	"compress/zlib"
	"encoding/hex"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"root-backend-service/internal/core/domain"
)

// Heurística de "PDF original de la ticketera" sobre los bytes, sin una librería de PDF: el productor y el creador
// (Info y XMP), las fechas de creación y modificación y las actualizaciones incrementales (lo que deja un editor que
// guarda cambios al final del archivo). No es infalible: frena las ediciones de todos los días (iLovePDF, Acrobat,
// "imprimir como PDF" una captura o una página retocada), no a alguien que arme un PDF a medida.

// editedPDFProducers son los productores/creadores que delatan un PDF editado, convertido o vuelto a imprimir. Se
// comparan en minúsculas, sin ® ni ™.
//
// HAY QUE CALIBRARLA con comprobantes reales de RedTickets, Tickantel, Passline, Abitab, etc.: si alguna ticketera
// genera sus PDF con una de estas herramientas (por ejemplo, un Chrome sin interfaz, que deja "Skia/PDF"), se
// rechazarían sus comprobantes y hay que sacarla o hacerle una excepción.
//
// Decisiones:
//   - "adobe acrobat" (Pro, Standard, Reader al guardar) es edición; "Acrobat Distiller" y "Adobe PDF Library" no: son
//     los motores que usan los sistemas que generan documentos (y InDesign), van en acrobatAllowed.
//   - wkhtmltopdf NO está: varias ticketeras lo usan para armar las entradas.
//   - iText NO está: RedTickets arma sus comprobantes con iText 5.5.9 (visto en uno real, 19/12).
//   - "Skia/PDF" y Chrome/Chromium son "imprimir como PDF" desde el navegador (lo más común para retocar un HTML y
//     sacarlo como PDF). Riesgo conocido: una ticketera con Puppeteer deja el mismo productor.
//   - Quartz PDFContext es el "exportar/imprimir como PDF" de macOS e iOS (Vista Previa, Pages, capturas compartidas).
var editedPDFProducers = []producerRule{
	{match: "ilovepdf"},
	{match: "smallpdf"},
	{match: "sejda"},
	{match: "pdfescape"},
	{match: "pdf24"},
	{match: "pdfelement"},
	{match: "wondershare"},
	{match: "nitro"},
	{match: "foxit phantompdf"},
	{match: "foxit pdf editor"},
	{match: "foxit editor"},
	{match: "pdf-xchange"},
	{match: "adobe acrobat"},
	{match: "acrobat pro"},
	{match: "canva", whole: true},
	{match: "microsoft word"},
	{match: "microsoft: print to pdf"},
	{match: "microsoft print to pdf"},
	{match: "google docs"},
	{match: "libreoffice"},
	{match: "openoffice"},
	{match: "pages", whole: true},
	{match: "quartz pdfcontext"},
	{match: "skia/pdf"},
	{match: "chrome"},
	{match: "chromium"},
	{match: "photoshop"},
	{match: "illustrator"},
	{match: "preview", whole: true},
	{match: "vista previa", whole: true},
	{match: "inkscape"},
	{match: "gimp"},
	{match: "camscanner"},
	{match: "adobe scan"},
}

// acrobatAllowed son los motores de Adobe que no implican edición (ver editedPDFProducers).
var acrobatAllowed = []string{"acrobat distiller", "adobe pdf library"}

type producerRule struct {
	match string
	// whole: tiene que ser todo el valor (o su primera palabra), para nombres comunes como "Pages" o "Preview".
	whole bool
}

// maxModifiedAfterCreation: un PDF generado de una vez tiene las dos fechas casi iguales.
const maxModifiedAfterCreation = 2 * time.Minute

// pdfFacts es lo que se lee del PDF para decidir.
type pdfFacts struct {
	Producers  []string // /Producer, /Creator, pdf:Producer, xmp:CreatorTool
	EOFCount   int
	Linearized bool
	DatePairs  [][2]time.Time // (creación, modificación), del Info y del XMP
}

var (
	infoStringKey = regexp.MustCompile(`/(Producer|Creator|CreationDate|ModDate)\s*([(<])`)
	xmpTag        = regexp.MustCompile(`(?s)<(pdf:Producer|xmp:CreatorTool|xmp:CreateDate|xmp:ModifyDate)(?:\s[^>]*)?>(.*?)</(?:pdf:Producer|xmp:CreatorTool|xmp:CreateDate|xmp:ModifyDate)>`)
	xmpAttr       = regexp.MustCompile(`(pdf:Producer|xmp:CreatorTool|xmp:CreateDate|xmp:ModifyDate)\s*=\s*"([^"]*)"`)
	xmlInnerTags  = regexp.MustCompile(`(?s)<[^>]+>`)
	metadataDict  = regexp.MustCompile(`/Type\s*/Metadata`)
	pdfDate       = regexp.MustCompile(`^D?:?(\d{4})(\d{2})?(\d{2})?(\d{2})?(\d{2})?(\d{2})?([Zz+\-])?(\d{2})?'?(\d{2})?'?`)
)

// isPDF: el encabezado %PDF- tiene que estar al principio (se toleran hasta 1024 bytes de basura, como los lectores).
func isPDF(data []byte) bool {
	head := data
	if len(head) > 1024 {
		head = head[:1024]
	}
	return bytes.Contains(head, []byte("%PDF-"))
}

// checkPDF rechaza los PDF editados (domain.ProofEditedPDFError).
func checkPDF(data []byte) error {
	facts := readPDFFacts(data)
	if editedPDF(facts) {
		return domain.ProofEditedPDFError()
	}
	return nil
}

func editedPDF(f pdfFacts) bool {
	for _, p := range f.Producers {
		if editorProducer(p) {
			return true
		}
	}
	// Cada guardado incremental agrega un %%EOF. Un PDF linealizado ("vista web rápida") trae dos de fábrica.
	if f.EOFCount > 1 && !(f.Linearized && f.EOFCount == 2) {
		return true
	}
	for _, pair := range f.DatePairs {
		created, modified := pair[0], pair[1]
		if !created.IsZero() && !modified.IsZero() && modified.Sub(created) > maxModifiedAfterCreation {
			return true
		}
	}
	return false
}

func editorProducer(value string) bool {
	v := strings.ToLower(strings.NewReplacer("®", "", "™", "", "(r)", "", "(tm)", "").Replace(value))
	v = strings.Join(strings.Fields(v), " ")
	if v == "" {
		return false
	}
	for _, allowed := range acrobatAllowed {
		if strings.Contains(v, allowed) {
			return false
		}
	}
	for _, rule := range editedPDFProducers {
		if rule.whole {
			first := v
			if i := strings.IndexAny(v, " /"); i >= 0 {
				first = v[:i]
			}
			if v == rule.match || first == rule.match {
				return true
			}
			continue
		}
		if strings.Contains(v, rule.match) {
			return true
		}
	}
	return false
}

func readPDFFacts(data []byte) pdfFacts {
	f := pdfFacts{EOFCount: bytes.Count(data, []byte("%%EOF"))}
	head := data
	if len(head) > 1024 {
		head = head[:1024]
	}
	f.Linearized = bytes.Contains(head, []byte("/Linearized"))

	// Info dict (puede haber varios si hubo guardados incrementales: se miran todos).
	var infoCreated, infoModified time.Time
	for _, m := range infoStringKey.FindAllSubmatchIndex(data, -1) {
		key := string(data[m[2]:m[3]])
		value, ok := readPDFString(data[m[4]:])
		if !ok {
			continue
		}
		switch key {
		case "Producer", "Creator":
			// Un /Creator dentro de /CreatorInfo es la herramienta con la que se dibujó una pieza del diseño (el
			// fondo de la entrada hecho en Illustrator), no quien armó el documento: el PDF de RedTickets
			// (iText 5.5.9) trae "/CreatorInfo<</Creator(Adobe Illustrator 26.0)…>>" y se rechazaba (19/12).
			if key == "Creator" && insideCreatorInfo(data, m[0]) {
				continue
			}
			f.Producers = append(f.Producers, value)
		case "CreationDate":
			if infoCreated.IsZero() {
				infoCreated = parsePDFDate(value)
			}
		case "ModDate":
			if infoModified.IsZero() {
				infoModified = parsePDFDate(value)
			}
		}
	}
	f.DatePairs = append(f.DatePairs, [2]time.Time{infoCreated, infoModified})

	// XMP: sin comprimir (lo más común) o en un stream /Metadata con FlateDecode.
	for _, xmp := range append([][]byte{data}, metadataStreams(data)...) {
		created, modified := readXMP(xmp, &f.Producers)
		if !created.IsZero() || !modified.IsZero() {
			f.DatePairs = append(f.DatePairs, [2]time.Time{created, modified})
		}
	}
	return f
}

// insideCreatorInfo dice si la clave en pos está dentro de un diccionario /CreatorInfo<<…>> (se mira hacia atrás
// hasta el "<<" que lo abre, sin cruzar un ">>").
func insideCreatorInfo(data []byte, pos int) bool {
	start := pos - 200
	if start < 0 {
		start = 0
	}
	before := data[start:pos]
	open := bytes.LastIndex(before, []byte("<<"))
	if open < 0 || bytes.Contains(before[open:], []byte(">>")) {
		return false
	}
	return bytes.HasSuffix(bytes.TrimRight(before[:open], " \t\r\n"), []byte("/CreatorInfo"))
}

func readXMP(data []byte, producers *[]string) (created, modified time.Time) {
	set := func(key, value string) {
		value = strings.TrimSpace(xmlInnerTags.ReplaceAllString(value, " "))
		switch key {
		case "pdf:Producer", "xmp:CreatorTool":
			if value != "" {
				*producers = append(*producers, value)
			}
		case "xmp:CreateDate":
			if created.IsZero() {
				created = parseXMPDate(value)
			}
		case "xmp:ModifyDate":
			if modified.IsZero() {
				modified = parseXMPDate(value)
			}
		}
	}
	for _, m := range xmpTag.FindAllSubmatch(data, -1) {
		set(string(m[1]), string(m[2]))
	}
	for _, m := range xmpAttr.FindAllSubmatch(data, -1) {
		set(string(m[1]), string(m[2]))
	}
	return created, modified
}

// metadataStreams devuelve el contenido descomprimido de los streams /Type /Metadata con FlateDecode (tope 1 MB).
func metadataStreams(data []byte) [][]byte {
	var out [][]byte
	for _, loc := range metadataDict.FindAllIndex(data, 16) {
		rest := data[loc[1]:]
		start := bytes.Index(rest, []byte("stream"))
		if start < 0 || start > 512 {
			continue
		}
		dict := rest[:start]
		body := rest[start+len("stream"):]
		body = bytes.TrimLeft(body, "\r\n")
		end := bytes.Index(body, []byte("endstream"))
		if end < 0 {
			continue
		}
		body = body[:end]
		if !bytes.Contains(dict, []byte("FlateDecode")) {
			continue // sin comprimir ya se leyó con el resto del archivo
		}
		r, err := zlib.NewReader(bytes.NewReader(body))
		if err != nil {
			continue
		}
		inflated, _ := io.ReadAll(io.LimitReader(r, 1<<20))
		_ = r.Close()
		out = append(out, inflated)
	}
	return out
}

// readPDFString lee un string de PDF que empieza en data[0]: literal "( … )" con escapes o hexadecimal "< … >".
// Los que empiezan con BOM UTF-16BE se decodifican.
func readPDFString(data []byte) (string, bool) {
	if len(data) == 0 {
		return "", false
	}
	var raw []byte
	switch data[0] {
	case '(':
		depth := 0
		for i := 0; i < len(data) && i < 4096; i++ {
			c := data[i]
			switch {
			case c == '\\' && i+1 < len(data):
				i++
				e := data[i]
				switch e {
				case 'n':
					raw = append(raw, '\n')
				case 'r':
					raw = append(raw, '\r')
				case 't':
					raw = append(raw, '\t')
				case 'b':
					raw = append(raw, '\b')
				case 'f':
					raw = append(raw, '\f')
				case '\r', '\n':
					if e == '\r' && i+1 < len(data) && data[i+1] == '\n' {
						i++
					}
				default:
					if e >= '0' && e <= '7' {
						n, j := 0, i
						for ; j < len(data) && j < i+3 && data[j] >= '0' && data[j] <= '7'; j++ {
							n = n*8 + int(data[j]-'0')
						}
						raw = append(raw, byte(n))
						i = j - 1
					} else {
						raw = append(raw, e)
					}
				}
			case c == '(':
				if depth > 0 {
					raw = append(raw, c)
				}
				depth++
			case c == ')':
				depth--
				if depth == 0 {
					return decodePDFText(raw), true
				}
				raw = append(raw, c)
			default:
				raw = append(raw, c)
			}
		}
		return "", false
	case '<':
		end := bytes.IndexByte(data, '>')
		if end < 0 || end > 8192 {
			return "", false
		}
		h := strings.Join(strings.Fields(string(data[1:end])), "")
		if len(h)%2 == 1 {
			h += "0"
		}
		decoded, err := hex.DecodeString(h)
		if err != nil {
			return "", false
		}
		return decodePDFText(decoded), true
	}
	return "", false
}

func decodePDFText(raw []byte) string {
	if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
		units := make([]uint16, 0, (len(raw)-2)/2)
		for i := 2; i+1 < len(raw); i += 2 {
			units = append(units, uint16(raw[i])<<8|uint16(raw[i+1]))
		}
		return string(utf16.Decode(units))
	}
	// PDFDocEncoding: para lo que importa (nombres de programas) alcanza con tratarlo como Latin-1.
	runes := make([]rune, len(raw))
	for i, b := range raw {
		runes[i] = rune(b)
	}
	return string(runes)
}

// parsePDFDate lee "D:YYYYMMDDHHmmSSOHH'mm'" (todo después del año es opcional). Cero si no se entiende.
func parsePDFDate(value string) time.Time {
	m := pdfDate.FindStringSubmatch(strings.TrimSpace(value))
	if m == nil {
		return time.Time{}
	}
	num := func(s string, def int) int {
		if s == "" {
			return def
		}
		n, _ := strconv.Atoi(s)
		return n
	}
	loc := time.UTC
	if sign := m[7]; sign == "+" || sign == "-" {
		offset := num(m[8], 0)*3600 + num(m[9], 0)*60
		if sign == "-" {
			offset = -offset
		}
		loc = time.FixedZone("", offset)
	}
	return time.Date(num(m[1], 0), time.Month(num(m[2], 1)), num(m[3], 1), num(m[4], 0), num(m[5], 0), num(m[6], 0), 0, loc)
}

// parseXMPDate lee las fechas ISO 8601 del XMP (con o sin zona, con o sin segundos).
func parseXMPDate(value string) time.Time {
	value = strings.TrimSpace(value)
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02T15:04Z07:00", "2006-01-02T15:04", "2006-01-02"} {
		if t, err := time.Parse(layout, value); err == nil {
			return t
		}
	}
	return time.Time{}
}
