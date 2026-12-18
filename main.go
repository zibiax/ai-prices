// ai-prices: tracks Swedish PC component prices from Prisjakt and serves a
// "should I buy now?" site. One binary: HTTP server + twice-daily scraper.
package main

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	_ "time/tzdata" // the runtime image has no zoneinfo
)

//go:embed web
var webFS embed.FS

type server struct {
	db       *sql.DB
	data     atomic.Pointer[[]byte] // cached /api/data JSON
	etag     atomic.Value           // string
	scraping sync.Mutex
	nextScan atomic.Int64
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	recompute := flag.Bool("recompute", false, "recompute all summary points from raw observations, then exit")
	scrapeOnce := flag.Bool("scrape", false, "run one scrape now, then exit")
	history := flag.Int("history", 0, "backfill the cheapest-price charts from Prisjakt's product price history, fetching the `N` cheapest products per capacity or GPU chip, then exit")
	flag.Parse()

	dbPath := env("DB_PATH", "data/prices.db")
	db, err := openDB(dbPath)
	if err != nil {
		log.Fatalf("open %s: %v", dbPath, err)
	}
	defer db.Close()
	s := &server{db: db}

	if *recompute {
		if err := backfillPoints(db, true); err != nil {
			log.Fatal(err)
		}
		if err := computeHistPoints(db); err != nil {
			log.Fatal(err)
		}
		log.Print("recomputed all points")
		return
	}
	if err := backfillPoints(db, false); err != nil {
		log.Fatalf("backfill: %v", err)
	}
	if *history > 0 {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := fetchHistory(ctx, db, *history); err != nil {
			log.Printf("history: %v (run again to resume)", err)
		}
		if err := computeHistPoints(db); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *scrapeOnce {
		s.scrape(context.Background())
		return
	}
	if err := s.refresh(); err != nil {
		log.Fatalf("build data: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go s.schedule(ctx, parseHours(env("SCRAPE_HOURS", "7,19")))

	addr := env("ADDR", ":5090")
	srv := &http.Server{Addr: addr, Handler: s.routes(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shCtx)
	}()
	log.Printf("listening on %s (db %s)", addr, dbPath)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}

// ---- scraping & scheduling

func (s *server) scrape(ctx context.Context) {
	if !s.scraping.TryLock() {
		log.Print("scrape already running")
		return
	}
	defer s.scraping.Unlock()
	start := time.Now()
	runID, err := newRun(s.db, start.Unix())
	if err != nil {
		log.Printf("scrape: %v", err)
		return
	}
	log.Printf("scrape run %d started", runID)
	for i, c := range categories {
		if i > 0 {
			if sleepCtx(ctx, requestDelay) != nil {
				return
			}
		}
		t := time.Now()
		total, prods, err := scrapeCategory(ctx, c.Path)
		if err != nil {
			log.Printf("  %s: FAILED: %v", c.Key, err)
			continue
		}
		if err := saveCategory(s.db, runID, c.Key, total, prods); err != nil {
			log.Printf("  %s: save failed: %v", c.Key, err)
			continue
		}
		log.Printf("  %s: %d/%d products in %s", c.Key, len(prods), total, time.Since(t).Round(time.Second))
	}
	if err := computePoints(s.db, runID); err != nil {
		log.Printf("points: %v", err)
	}
	if err := s.refresh(); err != nil {
		log.Printf("refresh: %v", err)
	}
	log.Printf("scrape run %d done in %s", runID, time.Since(start).Round(time.Second))
}

func parseHours(spec string) []int {
	var hs []int
	for _, f := range strings.Split(spec, ",") {
		if h, err := strconv.Atoi(strings.TrimSpace(f)); err == nil && h >= 0 && h < 24 {
			hs = append(hs, h)
		}
	}
	if len(hs) == 0 {
		hs = []int{7, 19}
	}
	return hs
}

func nextAt(now time.Time, hours []int) time.Time {
	var best time.Time
	for _, h := range hours {
		t := time.Date(now.Year(), now.Month(), now.Day(), h, 0, 0, 0, now.Location())
		if !t.After(now) {
			t = t.AddDate(0, 0, 1)
		}
		if best.IsZero() || t.Before(best) {
			best = t
		}
	}
	return best
}

func (s *server) schedule(ctx context.Context, hours []int) {
	// Catch up if the last scan is older than one scheduling interval.
	var last sql.NullInt64
	s.db.QueryRow("SELECT MAX(ts) FROM runs").Scan(&last)
	gap := time.Duration(24/len(hours)) * time.Hour
	if !last.Valid || time.Since(time.Unix(last.Int64, 0)) > gap+time.Hour {
		log.Print("last scan is stale, scraping now")
		s.scrape(ctx)
	}
	for {
		next := nextAt(time.Now(), hours).Add(time.Duration(rand.Int64N(int64(15 * time.Minute))))
		s.nextScan.Store(next.Unix())
		s.refresh()
		log.Printf("next scan at %s", next.Format("2006-01-02 15:04"))
		select {
		case <-time.After(time.Until(next)):
			s.scrape(ctx)
		case <-ctx.Done():
			return
		}
	}
}

// ---- HTTP

func (s *server) refresh() error {
	d, err := buildAPIData(s.db)
	if err != nil {
		return err
	}
	d.NextScan = s.nextScan.Load()
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	s.data.Store(&b)
	s.etag.Store(fmt.Sprintf(`"%d-%d"`, d.LastScan, d.NextScan))
	return nil
}

func (s *server) routes() http.Handler {
	static, _ := fs.Sub(webFS, "web")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFileFS(w, r, static, "index.html")
	})
	staticHandler := http.FileServerFS(static)
	mux.HandleFunc("GET /static/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=86400")
		staticHandler.ServeHTTP(w, r)
	})
	// browsers and crawlers ask for /favicon.ico at the root regardless of the <link>
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=86400")
		http.ServeFileFS(w, r, static, "static/favicon.ico")
	})
	mux.HandleFunc("GET /api/data", func(w http.ResponseWriter, r *http.Request) {
		etag, _ := s.etag.Load().(string)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "public, max-age=300")
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Write(*s.data.Load())
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })
	return securityHeaders(mux)
}

func securityHeaders(h http.Handler) http.Handler {
	csp := "default-src 'self'; style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; " +
		"font-src https://fonts.gstatic.com; img-src 'self' data:; connect-src 'self'; " +
		"frame-ancestors 'none'; base-uri 'none'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", csp)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.ServeHTTP(w, r)
	})
}
