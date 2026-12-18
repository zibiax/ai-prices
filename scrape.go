package main

// Fetching and parsing Prisjakt category listings. Each category page embeds its
// product list as window.__REACT_QUERY_STATE__ = JSON.parse('<JS string>').

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	baseURL   = "https://www.prisjakt.nu"
	pageSize  = 44
	userAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36"
)

// Delay between requests, plus up to one second of jitter. Be polite.
var requestDelay = 1500 * time.Millisecond

type Product struct {
	ID        int64
	Name      string
	Price     int64 // lowest price, kr; 0 when unpriced
	PriceShip int64
	Stores    int
	Stock     string
	Chip      string  // GPUs: "NVIDIA GeForce RTX 5070"
	CapGB     float64 // RAM/storage capacity in GB; 0 when unknown
	Form      string
	Variant   string // GPUs: VRAM ("16GB"); SSDs: interface ("PCIe 4.0", "SATA")
}

var httpClient = &http.Client{Timeout: 30 * time.Second}

type httpError struct{ code int }

func (e httpError) Error() string { return fmt.Sprintf("HTTP %d", e.code) }

func fetch(ctx context.Context, url string) (string, error) {
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			wait := time.Duration(10<<(attempt-1)) * time.Second
			log.Printf("  retry %d in %s: %v", attempt, wait, lastErr)
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("User-Agent", userAgent)
		req.Header.Set("Accept", "text/html")
		req.Header.Set("Accept-Language", "sv-SE,sv;q=0.9")
		resp, err := httpClient.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 20<<20))
		resp.Body.Close()
		if resp.StatusCode != 200 {
			lastErr = httpError{resp.StatusCode}
			if resp.StatusCode < 500 && resp.StatusCode != 429 {
				return "", lastErr // 404 etc: retrying won't help
			}
			continue
		}
		if err != nil {
			lastErr = err
			continue
		}
		return string(body), nil
	}
	return "", fmt.Errorf("giving up on %s: %w", url, lastErr)
}

// scrapeCategory walks every listing page of one category.
func scrapeCategory(ctx context.Context, path string) (total int, products []Product, err error) {
	seen := map[int64]bool{}
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	for offset := 0; ; offset += pageSize {
		url := baseURL + path
		if offset > 0 {
			url += sep + "offset=" + strconv.Itoa(offset)
		}
		html, err := fetch(ctx, url)
		if err != nil {
			return 0, nil, err
		}
		t, page, err := parseListing(html)
		if err != nil {
			return 0, nil, fmt.Errorf("%s: %w", url, err)
		}
		total = t
		for _, p := range page {
			if !seen[p.ID] {
				seen[p.ID] = true
				products = append(products, p)
			}
		}
		if len(page) == 0 || offset+pageSize >= total {
			return total, products, nil
		}
		if err := sleepCtx(ctx, requestDelay+time.Duration(rand.Int64N(int64(time.Second)))); err != nil {
			return 0, nil, err
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ---- parsing

// flexInt accepts 123, "123" or null.
type flexInt int64

func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return err
	}
	*f = flexInt(v)
	return nil
}

type rawProduct struct {
	ID           flexInt `json:"id"`
	Name         string  `json:"name"`
	StockStatus  string  `json:"stockStatus"`
	PriceSummary *struct {
		Regular         flexInt `json:"regular"`
		IncludeShipping flexInt `json:"includeShipping"`
		Count           flexInt `json:"count"`
	} `json:"priceSummary"`
	Properties *struct {
		Nodes []struct {
			Name   string  `json:"name"`
			Pretty *string `json:"pretty"`
		} `json:"nodes"`
	} `json:"properties"`
}

type queryState struct {
	Queries []struct {
		State struct {
			Data struct {
				ProductCollection *struct {
					Slices []struct {
						Typename      string       `json:"__typename"`
						ProductsCount flexInt      `json:"productsCount"`
						Products      []rawProduct `json:"products"`
					} `json:"slices"`
				} `json:"productCollection"`
			} `json:"data"`
		} `json:"state"`
	} `json:"queries"`
}

const stateMarker = "window.__REACT_QUERY_STATE__"

func parseListing(html string) (int, []Product, error) {
	i := strings.Index(html, stateMarker)
	if i < 0 {
		return 0, nil, errors.New("no __REACT_QUERY_STATE__ (page layout changed?)")
	}
	j := strings.Index(html[i:], "JSON.parse('")
	if j < 0 {
		return 0, nil, errors.New("no JSON.parse after state marker")
	}
	js, err := unescapeJSString(html[i+j+len("JSON.parse('"):])
	if err != nil {
		return 0, nil, err
	}
	var st queryState
	if err := json.Unmarshal([]byte(js), &st); err != nil {
		return 0, nil, fmt.Errorf("decode state: %w", err)
	}
	for _, q := range st.Queries {
		pc := q.State.Data.ProductCollection
		if pc == nil {
			continue
		}
		for _, s := range pc.Slices {
			if s.Typename != "ProductsSlice" {
				continue
			}
			out := make([]Product, 0, len(s.Products))
			for _, rp := range s.Products {
				out = append(out, convert(rp))
			}
			return int(s.ProductsCount), out, nil
		}
	}
	return 0, nil, errors.New("no ProductsSlice in state")
}

func convert(rp rawProduct) Product {
	props := map[string]string{}
	if rp.Properties != nil {
		for _, n := range rp.Properties.Nodes {
			if n.Pretty != nil {
				props[n.Name] = *n.Pretty
			}
		}
	}
	p := Product{ID: int64(rp.ID), Name: rp.Name, Stock: rp.StockStatus,
		Chip: props["Grafikprocessor"], Form: props["Formfaktor"]}
	if ps := rp.PriceSummary; ps != nil {
		p.Price, p.PriceShip, p.Stores = int64(ps.Regular), int64(ps.IncludeShipping), int(ps.Count)
	}
	if p.Chip == "" {
		capText := props["Minneskapacitet"]
		if capText == "" {
			capText = props["Lagringskapacitet"]
		}
		p.CapGB = capacityGB(capText, p.Name)
		p.Variant = ssdInterface(props["Gränssnitt"], p.Name)
	} else {
		p.Variant = vram(props["Minneskapacitet"], p.Name)
	}
	return p
}

var (
	pcieRe = regexp.MustCompile(`(?i)PCIe\s*(?:Gen\s*)?(\d)(?:\.0)?|\bGen\s*(\d)(?:x\d)?\b`)
	vramRe = regexp.MustCompile(`(?i)(\d+)\s*GB`)
)

// ssdInterface normalises "PCIe Gen4 x4 NVMe" to "PCIe 4.0"; falls back to the name.
func ssdInterface(text, name string) string {
	for _, s := range []string{text, name} {
		if m := pcieRe.FindStringSubmatch(s); m != nil {
			return "PCIe " + m[1] + m[2] + ".0"
		}
		if strings.Contains(strings.ToUpper(s), "SATA") {
			return "SATA"
		}
	}
	return ""
}

// vram normalises "16GB" / "16 GB"; falls back to the last "NGB" in the name.
func vram(text, name string) string {
	if m := vramRe.FindStringSubmatch(text); m != nil {
		return m[1] + "GB"
	}
	if ms := vramRe.FindAllStringSubmatch(name, -1); ms != nil {
		return ms[len(ms)-1][1] + "GB"
	}
	return ""
}

// unescapeJSString decodes a single-quoted JS string literal body up to its
// closing quote.
func unescapeJSString(s string) (string, error) {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		c := s[i]
		if c == '\'' {
			return b.String(), nil
		}
		if c != '\\' {
			r, size := utf8.DecodeRuneInString(s[i:])
			b.WriteRune(r)
			i += size
			continue
		}
		if i+1 >= len(s) {
			break
		}
		e := s[i+1]
		i += 2
		switch e {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case 'v':
			b.WriteByte('\v')
		case '0':
			b.WriteByte(0)
		case '\n': // line continuation
		case 'x':
			if i+2 > len(s) {
				return "", errors.New("bad \\x escape")
			}
			v, err := strconv.ParseUint(s[i:i+2], 16, 8)
			if err != nil {
				return "", err
			}
			b.WriteRune(rune(v))
			i += 2
		case 'u':
			if i+4 > len(s) {
				return "", errors.New("bad \\u escape")
			}
			v, err := strconv.ParseUint(s[i:i+4], 16, 16)
			if err != nil {
				return "", err
			}
			i += 4
			r := rune(v)
			if utf16.IsSurrogate(r) && i+6 <= len(s) && s[i] == '\\' && s[i+1] == 'u' {
				if v2, err := strconv.ParseUint(s[i+2:i+6], 16, 16); err == nil {
					if pair := utf16.DecodeRune(r, rune(v2)); pair != utf8.RuneError {
						r = pair
						i += 6
					}
				}
			}
			b.WriteRune(r)
		default:
			b.WriteByte(e)
		}
	}
	return "", errors.New("unterminated JS string")
}

var (
	capRe = regexp.MustCompile(`(?i)(\d+(?:[.,]\d+)?)\s*(TB|GB)`)
	kitRe = regexp.MustCompile(`(?i)(\d+)\s*x\s*(\d+)\s*GB`)
)

// capacityGB parses "32 GB" / "1 TB", falling back to the product name
// ("2x16GB" counts as 32).
func capacityGB(text, name string) float64 {
	parse := func(s string) float64 {
		m := capRe.FindStringSubmatch(strings.ReplaceAll(s, " ", " "))
		if m == nil {
			return 0
		}
		v, _ := strconv.ParseFloat(strings.Replace(m[1], ",", ".", 1), 64)
		if strings.EqualFold(m[2], "TB") {
			v *= 1000
		}
		return v
	}
	if v := parse(text); v > 0 {
		return v
	}
	if m := kitRe.FindStringSubmatch(name); m != nil {
		a, _ := strconv.Atoi(m[1])
		c, _ := strconv.Atoi(m[2])
		return float64(a * c)
	}
	return parse(name)
}
