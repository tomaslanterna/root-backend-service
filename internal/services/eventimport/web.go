package eventimport

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/net/html"
)

// UserAgent identifies the importer to the sites it reads.
const UserAgent = "RootEventsBot/1.0"

const (
	maxPageBytes  = 1 << 20
	maxImageBytes = 8 << 20
	minImageBytes = 15 << 10
	// maxVisibleText caps what the ticket reader sends to Gemini (before, 500 KB of raw HTML).
	maxVisibleText = 40_000
)

// Page is what we keep from a fetched event or ticket page.
type Page struct {
	FinalURL string
	Title    string
	Article  bool // og:type says this is a news/blog article, not an event page
	// Images the page declares for the event, in this order: JSON-LD image,
	// og:image, twitter:image, image_src, then the images it preloads (the hero
	// image of Bombo and Sold Out, where the share image is a banner or a card).
	// Absolute URLs. Which one is the flyer is decided by bestFlyer.
	Images  []string
	Text    string // visible text, lowercased and normalized
	Visible string // visible text as written (prices keep their punctuation), for the ticket reader
	Events  []LDEvent
}

// Web fetches pages and images. URLs come from an LLM, so every connection
// refuses private addresses and every host's robots.txt is honoured.
type Web struct {
	client *http.Client
	mu     sync.Mutex
	robots map[string]*robotsRules
	last   map[string]time.Time
	delay  map[string]time.Duration // Crawl-delay per host, from robots.txt
}

func NewWeb() *Web {
	dialer := &net.Dialer{
		Timeout: 8 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			if ip := net.ParseIP(host); ip == nil || !publicIP(ip) {
				return fmt.Errorf("dirección no permitida: %s", host)
			}
			return nil
		},
	}
	return &Web{
		robots: map[string]*robotsRules{},
		last:   map[string]time.Time{},
		delay:  map[string]time.Duration{},
		client: &http.Client{
			Timeout:   20 * time.Second,
			Transport: &http.Transport{DialContext: dialer.DialContext, MaxIdleConns: 10, ResponseHeaderTimeout: 15 * time.Second},
			CheckRedirect: func(_ *http.Request, via []*http.Request) error {
				if len(via) >= 5 {
					return errors.New("demasiadas redirecciones")
				}
				return nil
			},
		},
	}
}

func publicIP(ip net.IP) bool {
	return !(ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() || ip.Equal(net.IPv4bcast))
}

// get issues a request politely: at most one per host every 1.5 s (or the
// host's robots.txt Crawl-delay, up to 15 s), and a
// 429/503 is retried after the server's Retry-After (capped), twice at most.
func (w *Web) get(ctx context.Context, rawURL, accept string) (*http.Response, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("URL no válida: %q", rawURL)
	}
	for attempt := 0; ; attempt++ {
		if err := w.wait(ctx, u.Hostname()); err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", UserAgent)
		req.Header.Set("Accept", accept)
		resp, err := w.client.Do(req)
		if err != nil || attempt >= 2 || (resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode != http.StatusServiceUnavailable) {
			return resp, err
		}
		delay := retryAfter(resp.Header.Get("Retry-After"), time.Duration(5*(attempt+1))*time.Second)
		resp.Body.Close()
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// retryAfter reads a Retry-After in seconds, capped at 30 s.
func retryAfter(header string, fallback time.Duration) time.Duration {
	if secs, err := strconv.Atoi(strings.TrimSpace(header)); err == nil && secs >= 0 {
		fallback = time.Duration(secs) * time.Second
	}
	if fallback > 30*time.Second {
		return 30 * time.Second
	}
	return fallback
}

// wait spaces requests to the same host.
func (w *Web) wait(ctx context.Context, host string) error {
	w.mu.Lock()
	gap := 1500 * time.Millisecond
	if d := w.delay[host]; d > gap {
		gap = d
	}
	next := w.last[host].Add(gap)
	if now := time.Now(); next.Before(now) {
		next = now
	}
	w.last[host] = next
	w.mu.Unlock()
	select {
	case <-time.After(time.Until(next)):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// BlockedHosts are never read, whatever their robots.txt says. Alpogo and
// Underpass publish Cloudflare content signals that forbid using their pages
// with AI (ai-train=no) and block AI crawlers by name: the importer passes
// them to Gemini, so it stays out (checked 2026-12-14).
var BlockedHosts = []string{"alpogo.com", "underpass.com.ar"}

func blockedHost(host string) bool {
	host = strings.ToLower(host)
	for _, b := range BlockedHosts {
		if host == b || strings.HasSuffix(host, "."+b) {
			return true
		}
	}
	return false
}

// Allowed reports whether we may read rawURL: not a blocked host and allowed
// by the host's robots.txt.
func (w *Web) Allowed(ctx context.Context, rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" || blockedHost(u.Hostname()) {
		return false
	}
	key := u.Scheme + "://" + u.Host
	w.mu.Lock()
	rules, ok := w.robots[key]
	w.mu.Unlock()
	if !ok {
		rules = w.loadRobots(ctx, key)
		w.mu.Lock()
		w.robots[key] = rules
		if rules.crawlDelay > 0 {
			w.delay[u.Hostname()] = min(rules.crawlDelay, 15*time.Second)
		}
		w.mu.Unlock()
	}
	return rules.allows(u.EscapedPath() + queryPart(u))
}

func queryPart(u *url.URL) string {
	if u.RawQuery == "" {
		return ""
	}
	return "?" + u.RawQuery
}

func (w *Web) loadRobots(ctx context.Context, origin string) *robotsRules {
	resp, err := w.get(ctx, origin+"/robots.txt", "text/plain")
	if err != nil {
		return &robotsRules{denyAll: true} // can't tell: stay out
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode >= 500:
		return &robotsRules{denyAll: true}
	case resp.StatusCode >= 400:
		return &robotsRules{} // no robots.txt: everything is allowed
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	return parseRobots(string(body))
}

// Fetch downloads an HTML page, if robots.txt allows it.
func (w *Web) Fetch(ctx context.Context, rawURL string) (*Page, error) {
	if !w.Allowed(ctx, rawURL) {
		return nil, fmt.Errorf("robots.txt no permite leer %s", rawURL)
	}
	resp, err := w.get(ctx, rawURL, "text/html,application/xhtml+xml")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s respondió %d", rawURL, resp.StatusCode)
	}
	if !w.Allowed(ctx, resp.Request.URL.String()) { // a redirect may leave the allowed host
		return nil, fmt.Errorf("robots.txt no permite leer %s", resp.Request.URL)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPageBytes))
	if err != nil {
		return nil, err
	}
	return parsePage(resp.Request.URL, body), nil
}

// ResolveRedirect follows Google's grounding redirect to the real page URL
// without reading the target page.
func (w *Web) ResolveRedirect(ctx context.Context, rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() != "vertexaisearch.cloud.google.com" {
		return rawURL, nil
	}
	client := *w.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", UserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if loc := resp.Header.Get("Location"); loc != "" {
		return cleanURL(loc), nil
	}
	return "", errors.New("redirección sin destino")
}

// DownloadImage fetches an image and checks it is a real JPEG, PNG or WebP
// file of reasonable size. Whether it is a good flyer is decided by the importer
// (flyer_image.go).
func (w *Web) DownloadImage(ctx context.Context, rawURL string) ([]byte, string, error) {
	if !w.Allowed(ctx, rawURL) {
		return nil, "", fmt.Errorf("robots.txt no permite leer %s", rawURL)
	}
	resp, err := w.get(ctx, rawURL, "image/jpeg,image/png,image/webp")
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("imagen respondió %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxImageBytes+1))
	if err != nil {
		return nil, "", err
	}
	return data, ImageType(data), checkImage(data)
}

// checkImage accepts real JPEG/PNG/WebP files big enough to be a flyer: at
// least 400 px wide and 300 px tall (wide banners are fine, thumbnails are not).
func checkImage(data []byte) error {
	if len(data) > maxImageBytes {
		return errors.New("imagen demasiado grande")
	}
	if len(data) < minImageBytes {
		return errors.New("imagen demasiado chica para ser un flyer")
	}
	var width, height int
	switch ImageType(data) {
	case "image/jpeg", "image/png":
		cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			return fmt.Errorf("imagen ilegible: %w", err)
		}
		width, height = cfg.Width, cfg.Height
	case "image/webp":
		w, h, err := webpSize(data)
		if err != nil {
			return err
		}
		width, height = w, h
	default:
		return errors.New("el archivo no es una imagen JPEG, PNG o WebP")
	}
	if width < 400 || height < 300 {
		return fmt.Errorf("imagen de %dx%d, muy chica", width, height)
	}
	return nil
}

// webpSize reads the canvas size from a WebP header (lossy VP8, lossless VP8L
// or extended VP8X), without decoding the image.
func webpSize(data []byte) (int, int, error) {
	if len(data) < 30 {
		return 0, 0, errors.New("WebP ilegible")
	}
	chunk := data[12:]
	switch string(chunk[:4]) {
	case "VP8 ":
		if chunk[11] != 0x9d || chunk[12] != 0x01 || chunk[13] != 0x2a {
			return 0, 0, errors.New("WebP ilegible")
		}
		return int(uint16(chunk[14])|uint16(chunk[15])<<8) & 0x3fff, int(uint16(chunk[16])|uint16(chunk[17])<<8) & 0x3fff, nil
	case "VP8L":
		if chunk[8] != 0x2f {
			return 0, 0, errors.New("WebP ilegible")
		}
		b := uint32(chunk[9]) | uint32(chunk[10])<<8 | uint32(chunk[11])<<16 | uint32(chunk[12])<<24
		return int(b&0x3fff) + 1, int((b>>14)&0x3fff) + 1, nil
	case "VP8X":
		w := int(uint32(chunk[12])|uint32(chunk[13])<<8|uint32(chunk[14])<<16) + 1
		h := int(uint32(chunk[15])|uint32(chunk[16])<<8|uint32(chunk[17])<<16) + 1
		return w, h, nil
	}
	return 0, 0, errors.New("WebP ilegible")
}

// ImageType sniffs the real type of data from its bytes.
func ImageType(data []byte) string {
	switch {
	case bytes.HasPrefix(data, []byte{0xFF, 0xD8, 0xFF}):
		return "image/jpeg"
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	case len(data) > 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "image/webp"
	}
	return ""
}

// Extension returns the file extension for an image MIME type.
func Extension(mime string) string {
	return map[string]string{"image/jpeg": "jpg", "image/png": "png", "image/webp": "webp"}[mime]
}

func parsePage(base *url.URL, body []byte) *Page {
	page := &Page{FinalURL: base.String()}
	var text, visible strings.Builder
	var title, ogTitle, ld string
	inTitle, inLD, skip := false, false, 0
	var ldImgs, og, twitter, linked, preload []string
	z := html.NewTokenizer(bytes.NewReader(body))
	abs := func(raw string) string {
		ref, err := base.Parse(strings.TrimSpace(raw))
		if err != nil || (ref.Scheme != "http" && ref.Scheme != "https") || strings.TrimSpace(raw) == "" {
			return ""
		}
		return ref.String()
	}
	for {
		switch z.Next() {
		case html.ErrorToken:
			page.Title = clean(firstNonEmpty(ogTitle, title), 200)
			for _, ev := range page.Events {
				for _, img := range ev.Images {
					ldImgs = append(ldImgs, abs(img))
				}
			}
			// Best first: the flyer the page declares for the event, then its share images.
			page.Images = uniqueURLs(append(append(append(append(ldImgs, og...), twitter...), linked...), preload...)...)
			page.Text = normalize(text.String())
			page.Visible = clean(visible.String(), maxVisibleText)
			return page
		case html.StartTagToken, html.SelfClosingTagToken:
			name, hasAttr := z.TagName()
			attrs := map[string]string{}
			for hasAttr {
				var k, v []byte
				k, v, hasAttr = z.TagAttr()
				attrs[strings.ToLower(string(k))] = string(v)
			}
			switch string(name) {
			case "script":
				skip++
				if strings.Contains(strings.ToLower(attrs["type"]), "ld+json") {
					inLD, ld = true, ""
				}
			case "style", "noscript", "svg":
				skip++
			case "title":
				inTitle = true
			case "link":
				switch {
				case strings.EqualFold(attrs["rel"], "image_src"):
					linked = append(linked, abs(attrs["href"]))
				case strings.EqualFold(attrs["rel"], "preload") && strings.EqualFold(attrs["as"], "image") && attrs["href"] != "":
					preload = append(preload, abs(attrs["href"]))
				}
			case "meta":
				prop := strings.ToLower(firstNonEmpty(attrs["property"], attrs["name"]))
				switch prop {
				case "og:image", "og:image:url", "og:image:secure_url":
					og = append(og, abs(attrs["content"]))
				case "twitter:image", "twitter:image:src":
					twitter = append(twitter, abs(attrs["content"]))
				case "og:title":
					ogTitle = attrs["content"]
				case "og:type":
					page.Article = strings.EqualFold(strings.TrimSpace(attrs["content"]), "article")
				}
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			switch string(name) {
			case "script", "style", "noscript", "svg":
				if skip > 0 {
					skip--
				}
				if inLD && string(name) == "script" {
					page.Events = append(page.Events, parseLD(ld)...)
					inLD = false
				}
			case "title":
				inTitle = false
			}
		case html.TextToken:
			chunk := z.Text() // Text consumes the token: read it once
			switch {
			case inLD:
				ld += string(chunk)
			case inTitle:
				title += string(chunk)
			case skip == 0 && text.Len() < 200_000:
				text.Write(chunk)
				text.WriteByte(' ')
				visible.Write(chunk)
				visible.WriteByte(' ')
			}
		}
	}
}

// Event returns the page's schema.org event, if it declares exactly one
// (listings declare many, and then none of them is "the" event).
func (p *Page) Event() *LDEvent {
	if len(p.Events) != 1 {
		return nil
	}
	return &p.Events[0]
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// Matches reports whether the page talks about the event: at least half of
// the title's meaningful words appear in the page's title or text.
func (p *Page) Matches(title string) bool {
	want := tokens(title)
	if len(want) == 0 {
		return false
	}
	haystack := " " + normalize(p.Title) + " " + p.Text + " "
	found := 0
	for w := range want {
		if strings.Contains(haystack, " "+w+" ") {
			found++
		}
	}
	return float64(found)/float64(len(want)) >= 0.5
}
