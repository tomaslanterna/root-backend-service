package eventimport

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"math/rand"
	"net/url"
	"strings"
	"testing"
)

// noise paints r with random pixels: detail everywhere, like a flyer's text and photos.
func noise(img *image.RGBA, r image.Rectangle, seed int64) {
	rng := rand.New(rand.NewSource(seed))
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			img.Set(x, y, color.RGBA{uint8(rng.Intn(256)), uint8(rng.Intn(256)), uint8(rng.Intn(256)), 255})
		}
	}
}

// smooth paints r with a soft gradient: a blurred or flat background.
func smooth(img *image.RGBA, r image.Rectangle) {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			img.Set(x, y, color.RGBA{uint8(30 + x/40), uint8(20 + y/40), 40, 255})
		}
	}
}

func jpegOf(img image.Image) []byte {
	var buf bytes.Buffer
	_ = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90})
	return buf.Bytes()
}

// shareCard is what agendaelectronica.uy and other sites publish as og:image:
// the flyer shrunk onto a blurred 1200×630 background. EPIC presenta Malevo
// (12/12/2026) got one of these.
func shareCard() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 1200, 630))
	smooth(img, img.Bounds())
	noise(img, image.Rect(440, 25, 765, 605), 1)
	return jpegOf(img)
}

// poster is a flyer as the producer published it.
func poster(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	noise(img, img.Bounds(), 2)
	return jpegOf(img)
}

// plainSidesPoster is a real flyer with an empty, dark background and lines of
// text of different widths in the middle: no long straight edge.
func plainSidesPoster() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 1080, 1350))
	for y := 0; y < 1350; y++ {
		for x := 0; x < 1080; x++ {
			img.Set(x, y, color.RGBA{10, 10, 20, 255})
		}
	}
	rng := rand.New(rand.NewSource(3))
	for line := 0; line < 9; line++ {
		top := 200 + line*110
		half := 150 + rng.Intn(250)
		noise(img, image.Rect(540-half, top, 540+half, top+50), int64(line))
	}
	return jpegOf(img)
}

// storyLetterbox is a square flyer pasted in the middle of a 9:16 story.
func storyLetterbox() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 1080, 1920))
	smooth(img, img.Bounds())
	noise(img, image.Rect(0, 420, 1080, 1500), 4)
	return jpegOf(img)
}

func TestAnalyzeImageSpotsAddedBackgrounds(t *testing.T) {
	cases := []struct {
		name   string
		data   []byte
		padded bool
		why    string
	}{
		{"share card (EPIC)", shareCard(), true, "costados"},
		{"letterboxed story", storyLetterbox(), true, "arriba y abajo"},
		{"real flyer", poster(1080, 1350), false, ""},
		{"real flyer with plain sides", plainSidesPoster(), false, ""},
		{"horizontal banner", poster(1350, 500), false, ""},
	}
	for _, tc := range cases {
		info, err := analyzeImage(tc.data)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if info.Padded != tc.padded || !strings.Contains(info.Why, tc.why) {
			t.Errorf("%s: %+v", tc.name, info)
		}
	}
}

func TestUsableFlyer(t *testing.T) {
	for _, tc := range []struct {
		info ImageInfo
		ok   bool
	}{
		{ImageInfo{Width: 1080, Height: 1350}, true},
		{ImageInfo{Width: 800, Height: 1067}, true},
		{ImageInfo{Width: 600, Height: 600}, true},
		{ImageInfo{Width: 400, Height: 400}, false},  // thumbnail
		{ImageInfo{Width: 1080, Height: 400}, false}, // thin strip banner
		{ImageInfo{Width: 500, Height: 500}, false},
		{ImageInfo{Width: 1200, Height: 630, Padded: true, Why: "a los costados"}, false},
	} {
		if got := usableFlyer(tc.info) == ""; got != tc.ok {
			t.Errorf("%v: usable=%v, want %v (%s)", tc.info, got, tc.ok, usableFlyer(tc.info))
		}
	}
}

func TestBestFlyerPrefersPostersThenSize(t *testing.T) {
	c := func(url string, w, h, order int) flyerCandidate {
		return flyerCandidate{URL: url, Info: ImageInfo{Width: w, Height: h}, Order: order}
	}
	if got := bestFlyer([]flyerCandidate{c("banner", 1350, 500, 0), c("square", 1000, 1000, 1)}); got.URL != "square" {
		t.Errorf("a poster-shaped flyer beats a bigger banner: %s", got.URL)
	}
	if got := bestFlyer([]flyerCandidate{c("small", 800, 1067, 0), c("original", 1080, 1440, 1)}); got.URL != "original" {
		t.Errorf("the bigger rendition wins: %s", got.URL)
	}
	if got := bestFlyer([]flyerCandidate{c("first", 1080, 1350, 0), c("second", 1080, 1440, 1)}); got.URL != "first" {
		t.Errorf("close sizes: the page's order decides: %s", got.URL)
	}
	if got := bestFlyer([]flyerCandidate{c("banner", 1200, 628, 0)}); got.URL != "banner" {
		t.Errorf("a banner is fine when there is nothing else: %s", got.URL)
	}
	if bestFlyer(nil) != nil {
		t.Error("no candidates, no flyer")
	}
}

func TestFlyerURLsAskForTheOriginalAndSkipShareCards(t *testing.T) {
	got := flyerURLs([]string{
		"https://x.supabase.co/storage/v1/render/image/public/event-images/repaso/1480-Df.jpg?width=1200&height=630&resize=cover&format=webp",
		"https://x.supabase.co/storage/v1/render/image/public/event-images/repaso/1480-Df.jpg?width=800&resize=contain&format=webp",
		"https://x.supabase.co/storage/v1/object/public/event-images/share/1480-df6bdbe359.jpg",
		"https://soldout.ar/api/og/event/solomun-pde-2026-12-29?v=1",
		"https://pub.r2.dev/IMG_4091-1080x1350.webp",
		"https://files.wearebombo.com/artist/1701123790531-aa811fd8.jpeg",
		"https://files.wearebombo.com/artists/blob-e75e76a74230.webp",
	})
	want := []string{
		"https://x.supabase.co/storage/v1/object/public/event-images/repaso/1480-Df.jpg",
		"https://x.supabase.co/storage/v1/render/image/public/event-images/repaso/1480-Df.jpg?width=800&resize=contain&format=webp",
		"https://pub.r2.dev/IMG_4091-1080x1350.webp",
		"https://x.supabase.co/storage/v1/render/image/public/event-images/repaso/1480-Df.jpg?width=1200&height=630&resize=cover&format=webp",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s", strings.Join(got, "\n"))
	}
}

// imagePages serves a different image per URL.
type imagePages struct {
	fakePages
	images map[string][]byte
}

func (p imagePages) DownloadImage(_ context.Context, u string) ([]byte, string, error) {
	if data, ok := p.images[u]; ok {
		return data, ImageType(data), nil
	}
	return nil, "", fmt.Errorf("404")
}

func TestPickFlyerSkipsTheShareCardAndTheThumbnail(t *testing.T) {
	page := &Page{FinalURL: "https://agenda.example/epic", Images: []string{
		"https://agenda.example/og/epic-card.jpg",   // og:image: share card
		"https://agenda.example/thumb/epic-400.jpg", // thumbnail
		"https://agenda.example/flyers/epic.jpg",    // the flyer
		"https://agenda.example/banner/epic.jpg",    // a wide banner
	}}
	pages := imagePages{images: map[string][]byte{
		"https://agenda.example/og/epic-card.jpg":   shareCard(),
		"https://agenda.example/thumb/epic-400.jpg": poster(400, 400),
		"https://agenda.example/flyers/epic.jpg":    poster(1080, 1350),
		"https://agenda.example/banner/epic.jpg":    poster(1500, 560),
	}}
	imp := &Importer{Pages: pages}
	best := imp.pickFlyer(context.Background(), "EPIC presenta Malevo", []*Page{page})
	if best == nil || best.URL != "https://agenda.example/flyers/epic.jpg" || best.Info.Width != 1080 {
		t.Fatalf("%+v", best)
	}
	// Only the card and the thumbnail: no flyer, rather than a bad one.
	page.Images = page.Images[:2]
	if best := imp.pickFlyer(context.Background(), "EPIC", []*Page{page}); best != nil {
		t.Fatalf("a share card or a thumbnail is never the flyer: %+v", best.URL)
	}
}

func TestParsePageAddsPreloadedImages(t *testing.T) {
	page := parsePage(mustURL("https://wearebombo.com/evento/x"), []byte(`<html><head>
<meta property="og:image" content="https://files.wearebombo.com/events/banner.webp">
<link rel="preload" as="image" href="https://files.wearebombo.com/events/square.webp" fetchPriority="high"/>
<link rel="preload" as="font" href="/f.woff2"/>
</head></html>`))
	want := "https://files.wearebombo.com/events/banner.webp https://files.wearebombo.com/events/square.webp"
	if strings.Join(page.Images, " ") != want {
		t.Fatalf("%v", page.Images)
	}
}

func mustURL(raw string) *url.URL {
	u, err := url.Parse(raw)
	if err != nil {
		panic(err)
	}
	return u
}
