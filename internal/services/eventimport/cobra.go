package eventimport

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// CobraSource reads Cobra Ticket (cobraticket.uy). It has no sitemap and no
// JSON-LD: its event list is the /eventos page, and each event page carries the
// event as a JavaScript object (SvelteKit page data) with name, start, venue,
// coordinates, flyer and category.
type CobraSource struct {
	Web      siteFetcher
	Base     string // https://cobraticket.uy
	MaxPages int
}

func (c *CobraSource) Name() string { return "Cobra Ticket" }

var cobraEventLink = regexp.MustCompile(`href="(/e/[a-z0-9-]+)"`)

func (c *CobraSource) List(ctx context.Context, w Window, known func(string) bool) ([]Listing, error) {
	body, err := c.Web.Body(ctx, c.Base+"/eventos", 4<<20)
	if err != nil {
		return nil, fmt.Errorf("Cobra Ticket: listado: %w", err)
	}
	var links []string
	for _, m := range cobraEventLink.FindAllStringSubmatch(string(body), -1) {
		if link := c.Base + m[1]; !known(link) {
			links = append(links, link)
		}
	}
	links = uniqueURLs(links...)
	if max := c.MaxPages; max > 0 && len(links) > max {
		links = links[:max]
	} else if max == 0 && len(links) > 120 {
		links = links[:120]
	}
	var out []Listing
	failed := 0
	for _, link := range links {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		html, err := c.Web.Body(ctx, link, maxPageBytes)
		if err != nil {
			failed++
			log.Printf("Cobra Ticket: %s: %v", link, err)
			continue
		}
		base, _ := url.Parse(link)
		page := parsePage(base, html)
		ev, category, ok := parseCobraEvent(string(html))
		if !ok {
			continue
		}
		page.Events = []LDEvent{ev}
		page.Images = uniqueURLs(append(append([]string{}, ev.Images...), page.Images...)...)
		if l, ok := listingFromPage("Cobra Ticket", page, w); ok {
			l.Category = category
			out = append(out, l)
		}
	}
	log.Printf("Cobra Ticket: %d páginas leídas, %d eventos en la ventana", len(links)-failed, len(out))
	if len(links) > 0 && failed == len(links) {
		return nil, fmt.Errorf("Cobra Ticket: no se pudo leer ninguna página de evento")
	}
	return out, nil
}

// parseCobraEvent reads the event object embedded in a Cobra Ticket page:
//
//	props:{id:"…",code:"915720",…,name:"SOMOS Phonetec",description:"…",startAt:"2027-01-07 23:59:00",
//	  endAt:"…",status:"PUBLISHED",…,category:{id:"…",name:"Fiestas"},image:{url:"https://img…jpg"},
//	  location:{id:"…",name:"Ruta 104",address:"Ruta 104",region:"Maldonado",locality:"La Barra",latlng:{lat:-34.87,lng:-54.81}}}
func parseCobraEvent(html string) (LDEvent, string, bool) {
	i := strings.Index(html, "props:{id:")
	if i < 0 {
		return LDEvent{}, "", false
	}
	block := html[i:]
	if end := strings.Index(block, "</script>"); end > 0 {
		block = block[:end]
	}
	ev := LDEvent{
		Name:        jsField(block, "name"),
		StartDate:   jsField(block, "startAt"),
		EndDate:     jsField(block, "endAt"),
		Description: jsField(block, "description"),
	}
	if status := jsField(block, "status"); status != "" && status != "PUBLISHED" {
		ev.Status = "https://schema.org/EventCancelled"
	}
	if meta := after(block, "meta:{"); meta != "" {
		ev.Name = firstNonEmpty(jsField(meta, "title"), ev.Name)
	}
	if img := after(block, "image:{"); img != "" {
		ev.Images = nonEmptyAll([]string{jsField(img, "url")})
	}
	if cover := after(block, "imageCover:{"); cover != "" {
		ev.Images = append(ev.Images, nonEmptyAll([]string{jsField(cover, "url")})...)
	}
	category := ""
	if cat := after(block, "category:{"); cat != "" {
		category = jsField(cat, "name")
	}
	if loc := after(block, "location:{"); loc != "" {
		ev.Venue = jsField(loc, "name")
		ev.Street = jsField(loc, "address")
		ev.Region = jsField(loc, "region")
		ev.Locality = jsField(loc, "locality")
		ev.Country = "UY"
		if m := cobraLatLng.FindStringSubmatch(loc); m != nil {
			ev.Lat, ev.Lng = number(m[1]), number(m[2])
		}
	}
	return ev, category, ev.Name != "" && ev.StartDate != "" && ev.Venue != ""
}

var cobraLatLng = regexp.MustCompile(`latlng:\{lat:(-?[0-9.]+),lng:(-?[0-9.]+)\}`)

// after returns s from just past the first marker on (at most 4 KB), or "".
func after(s, marker string) string {
	i := strings.Index(s, marker)
	if i < 0 {
		return ""
	}
	s = s[i+len(marker):]
	if len(s) > 4096 {
		s = s[:4096]
	}
	return s
}

// jsField reads the first `key:"string"` (or key:number) of a JavaScript object
// literal, matching the key only at the start of a property.
func jsField(s, key string) string {
	for from := 0; ; {
		i := strings.Index(s[from:], key+":")
		if i < 0 {
			return ""
		}
		i += from
		from = i + len(key) + 1
		if i > 0 && s[i-1] != '{' && s[i-1] != ',' {
			continue
		}
		rest := s[from:]
		if !strings.HasPrefix(rest, `"`) {
			end := strings.IndexAny(rest, ",}")
			if end < 0 || strings.HasPrefix(rest, "null") {
				return ""
			}
			return strings.TrimSpace(rest[:end])
		}
		// Find the closing quote, skipping escaped ones.
		for j := 1; j < len(rest); j++ {
			switch rest[j] {
			case '\\':
				j++
			case '"':
				raw := strings.ReplaceAll(rest[:j+1], `\/`, "/")
				if v, err := strconv.Unquote(raw); err == nil {
					return strings.TrimSpace(v)
				}
				return strings.TrimSpace(rest[1:j])
			}
		}
		return ""
	}
}
