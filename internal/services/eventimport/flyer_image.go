package eventimport

import (
	"bytes"
	"context"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"log"
	"net/url"
	"sort"
	"strings"

	_ "golang.org/x/image/webp"
)

// Flyer rules. A flyer is the poster of the party as the producer published
// it: the app shows it whole, at its own proportion (root-web-app, EventFlyer),
// and draws its own blurred backdrop around it. So the importer must store the
// poster alone, big enough to read, and never a site's share card (the poster
// shrunk onto a blurred or solid 1200×630 background), a crop of it or a logo.
const (
	// MinFlyerShortSide and MinFlyerLongSide are the smallest flyer accepted, in
	// pixels: below that the line-up can't be read on a phone.
	MinFlyerShortSide = 500
	MinFlyerLongSide  = 600
	// A flyer is "poster shaped" when height/width is between these: square
	// (1080×1080) to story (1080×1920). Wider images are banners: accepted only
	// when there is nothing poster shaped.
	minPosterRatio = 0.8
	maxPosterRatio = 2.1
)

// ImageInfo is what the importer knows about a downloaded image.
type ImageInfo struct {
	Width, Height int
	// Padded is true when the picture is a smaller image placed on a background
	// that was added around it (blurred copy, solid bars): a share card or a
	// letterboxed flyer, not the flyer itself.
	Padded bool
	Why    string // why it is padded, for the log
}

// Poster reports whether the image has a poster's proportion.
func (i ImageInfo) Poster() bool {
	if i.Width == 0 {
		return false
	}
	r := float64(i.Height) / float64(i.Width)
	return r >= minPosterRatio && r <= maxPosterRatio
}

func (i ImageInfo) String() string {
	s := fmt.Sprintf("%dx%d", i.Width, i.Height)
	if i.Padded {
		s += " con fondo agregado (" + i.Why + ")"
	}
	return s
}

// usableFlyer explains why an image can't be an event's flyer ("" if it can).
func usableFlyer(info ImageInfo) string {
	short, long := min(info.Width, info.Height), max(info.Width, info.Height)
	switch {
	case short < MinFlyerShortSide || long < MinFlyerLongSide:
		return fmt.Sprintf("imagen de %dx%d, muy chica (mínimo %d px de lado corto y %d de lado largo)", info.Width, info.Height, MinFlyerShortSide, MinFlyerLongSide)
	case info.Padded:
		return "tiene un fondo agregado alrededor del flyer (" + info.Why + ")"
	}
	return ""
}

// flyerCandidate is a downloaded image that could be the flyer.
type flyerCandidate struct {
	URL   string
	Data  []byte
	MIME  string
	Info  ImageInfo
	Order int // position among the page's images: the page's own order breaks ties
}

// bestFlyer picks the flyer among usable candidates: poster-shaped images
// first, then the biggest, then the one the page lists first. It returns nil
// when there is none.
func bestFlyer(cands []flyerCandidate) *flyerCandidate {
	if len(cands) == 0 {
		return nil
	}
	sorted := append([]flyerCandidate{}, cands...)
	sort.SliceStable(sorted, func(a, b int) bool {
		x, y := sorted[a], sorted[b]
		if x.Info.Poster() != y.Info.Poster() {
			return x.Info.Poster()
		}
		// Same image in two sizes, or two flyers: the bigger one, unless they are
		// close (then the page's order decides).
		ax, ay := x.Info.Width*x.Info.Height, y.Info.Width*y.Info.Height
		if ax*10 > ay*13 || ay*10 > ax*13 {
			return ax > ay
		}
		return x.Order < y.Order
	})
	return &sorted[0]
}

// analyzeImage reads an image's size and checks whether a background was added
// around the real picture.
func analyzeImage(data []byte) (ImageInfo, error) {
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return ImageInfo{}, fmt.Errorf("imagen ilegible: %w", err)
	}
	b := img.Bounds()
	info := ImageInfo{Width: b.Dx(), Height: b.Dy()}
	info.Padded, info.Why = padded(img)
	return info, nil
}

// padded spots a picture placed on an added background (a share card, a
// letterboxed flyer). Such a background is flat (solid bars) or blurred (a
// blown-up copy of the flyer), so it has almost no fine detail, and the picture
// on it ends in a straight edge. Three things must hold on one axis: both
// outer bands have under 8% of the detail of the middle, the detailed part
// leaves a margin of at least 18% on each side, and where it starts and ends
// there is an edge running along most of the image (the border of the pasted
// picture). A real flyer with plain sides has text there, not a long edge.
func padded(img image.Image) (bool, string) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 40 || h < 40 {
		return false, ""
	}
	step := max(1, max(w, h)/320)
	g := grid{w: w / step, h: h / step}
	g.lum = make([]float64, g.w*g.h)
	for y := 0; y < g.h; y++ {
		for x := 0; x < g.w; x++ {
			r, gr, bl, _ := img.At(b.Min.X+x*step, b.Min.Y+y*step).RGBA()
			g.lum[y*g.w+x] = (0.299*float64(r) + 0.587*float64(gr) + 0.114*float64(bl)) / 257
		}
	}
	if ok, why := g.paddedAxis(false); ok {
		return true, "a los costados " + why
	}
	if ok, why := g.paddedAxis(true); ok {
		return true, "arriba y abajo " + why
	}
	return false, ""
}

// grid is a small luminance copy of an image (0-255).
type grid struct {
	w, h int
	lum  []float64
}

// at reads the grid along an axis: with rows=false, i is the column and j the
// row; with rows=true they swap, so one function checks both axes.
func (g grid) at(rows bool, i, j int) float64 {
	if rows {
		return g.lum[i*g.w+j]
	}
	return g.lum[j*g.w+i]
}

func (g grid) paddedAxis(rows bool) (bool, string) {
	n, m := g.w, g.h // positions along the axis, and length of each line
	if rows {
		n, m = g.h, g.w
	}
	if n < 20 || m < 20 {
		return false, ""
	}
	// Detail of each line: how much it changes towards its neighbours.
	e := make([]float64, n)
	for i := 0; i < n-1; i++ {
		for j := 0; j < m-1; j++ {
			e[i] += abs(g.at(rows, i+1, j)-g.at(rows, i, j)) + abs(g.at(rows, i, j+1)-g.at(rows, i, j))
		}
		e[i] /= float64(m)
	}
	band := func(from, to float64) float64 { return mean(e[int(from*float64(n)):int(to*float64(n))]) }
	left, right, middle := band(0, 0.08), band(0.92, 1), band(0.35, 0.65)
	if middle < 6 || max(left, right) > middle*0.08 {
		return false, ""
	}
	limit := middle * 0.35
	start, end := 0, n-2
	for start < n-1 && e[start] < limit {
		start++
	}
	for end > 0 && e[end] < limit {
		end--
	}
	if start >= end {
		return false, ""
	}
	if float64(start)/float64(n) < 0.18 || float64(n-1-end)/float64(n) < 0.18 {
		return false, ""
	}
	// The border of the pasted picture: an edge near start (and near end) that
	// runs along most of the line length.
	if g.edgeRun(rows, start) < 0.6 || g.edgeRun(rows, end) < 0.6 {
		return false, ""
	}
	return true, fmt.Sprintf("(la imagen ocupa el %d%% %s)", int(100*float64(end-start+1)/float64(n)), map[bool]string{false: "del ancho", true: "del alto"}[rows])
}

// edgeRun is the share of the line length (its middle 80%) where there is a
// visible step between neighbouring lines within two positions of i.
func (g grid) edgeRun(rows bool, i int) float64 {
	n, m := g.w, g.h
	if rows {
		n, m = g.h, g.w
	}
	from, to := int(0.1*float64(m)), int(0.9*float64(m))
	hits := 0
	for j := from; j < to; j++ {
		best := 0.0
		for k := max(0, i-3); k <= min(n-2, i+2); k++ {
			best = max(best, abs(g.at(rows, k+1, j)-g.at(rows, k, j)))
		}
		if best >= 6 {
			hits++
		}
	}
	return float64(hits) / float64(to-from)
}

func mean(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := 0.0
	for _, x := range v {
		s += x
	}
	return s / float64(len(v))
}

func abs(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}

// flyerURLs returns the image URLs to try for an event, best first: for each
// image the page declares, its original rendition when the site serves a
// resized or cropped one (Supabase Storage "render" URLs, used by
// agendaelectronica.uy and Eleven Flow), then the image itself. Share cards and
// logos are dropped.
//
// A rendition cropped to fill a box ("resize=cover") goes last: it is a crop of
// the flyer, only worth it when nothing else downloads.
func flyerURLs(images []string) []string {
	var out, cropped []string
	for _, img := range images {
		if genericImage(img) {
			continue
		}
		if orig := originalImage(img); orig != "" {
			out = append(out, orig)
		}
		if strings.Contains(img, "resize=cover") {
			cropped = append(cropped, img)
		} else {
			out = append(out, img)
		}
	}
	return uniqueURLs(append(out, cropped...)...)
}

// originalImage maps a Supabase Storage transformed image
// (/storage/v1/render/image/public/<bucket>/<file>?width=…&resize=cover) to the
// file as uploaded (/storage/v1/object/public/<bucket>/<file>): the uncropped
// flyer at full resolution.
func originalImage(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	const render = "/storage/v1/render/image/public/"
	if !strings.HasPrefix(u.Path, render) {
		return ""
	}
	u.Path = "/storage/v1/object/public/" + strings.TrimPrefix(u.Path, render)
	u.RawPath, u.RawQuery = "", ""
	return u.String()
}

// maxFlyerDownloads caps the images downloaded per event.
const maxFlyerDownloads = 8

// pickFlyer chooses the flyer among every image the pages declare (see chooseFlyer).
func (i *Importer) pickFlyer(ctx context.Context, title string, pages []*Page) *flyerCandidate {
	var urls []string
	for _, p := range pages {
		urls = append(urls, p.Images...)
	}
	return chooseFlyer(ctx, i.Pages.DownloadImage, title, urls)
}

// chooseFlyer downloads the candidate images (flyerURLs: originals first, no
// share cards or logos, at most maxFlyerDownloads), keeps the usable ones
// (usableFlyer) and returns the best (bestFlyer), or nil. Every rejected image
// is logged with the reason.
func chooseFlyer(ctx context.Context, download func(context.Context, string) ([]byte, string, error), title string, images []string) *flyerCandidate {
	var usable []flyerCandidate
	for n, img := range firstN(flyerURLs(uniqueURLs(images...)), maxFlyerDownloads) {
		data, mime, err := download(ctx, img)
		if err != nil {
			log.Printf("%q: imagen %s descartada: %v", title, img, err)
			continue
		}
		info, err := analyzeImage(data)
		if err != nil {
			log.Printf("%q: imagen %s descartada: %v", title, img, err)
			continue
		}
		if why := usableFlyer(info); why != "" {
			log.Printf("%q: imagen %s descartada: %s", title, img, why)
			continue
		}
		usable = append(usable, flyerCandidate{URL: img, Data: data, MIME: mime, Info: info, Order: n})
	}
	best := bestFlyer(usable)
	if best != nil && len(usable) > 1 {
		log.Printf("%q: flyer elegido entre %d: %s (%s)", title, len(usable), best.URL, best.Info)
	}
	return best
}
