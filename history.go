package main

// One-off backfill of the "cheapest in stock" charts from Prisjakt's own price
// history. Each product page embeds the last three months of its lowest price
// (one entry per change) in its Next.js flight data. We fetch the pages of the
// products that feed those charts, keep the entries in hist, and turn them into
// one value per day before our first scan, in hist_points.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const histSchema = `
CREATE TABLE IF NOT EXISTS hist(product_id INTEGER, ts INTEGER, price INTEGER,
  PRIMARY KEY(product_id, ts)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS hist_done(product_id INTEGER PRIMARY KEY, fetched INTEGER, items INTEGER);
CREATE TABLE IF NOT EXISTS hist_points(cat TEXT, ts INTEGER, key TEXT, value REAL,
  PRIMARY KEY(cat, key, ts)) WITHOUT ROWID;
`

type histItem struct {
	TS    int64
	Price int64 // kr
}

var flightRe = regexp.MustCompile(`self\.__next_f\.push\(\[1,("(?:[^"\\]|\\.)*")\]\)`)

// parseHistory extracts the embedded price history from a product page.
func parseHistory(html string) ([]histItem, error) {
	var flight strings.Builder
	for _, m := range flightRe.FindAllStringSubmatch(html, -1) {
		var s string
		if err := json.Unmarshal([]byte(m[1]), &s); err != nil {
			continue
		}
		flight.WriteString(s)
	}
	f := flight.String()
	if f == "" {
		return nil, errors.New("no Next.js flight data (page layout changed?)")
	}
	const marker = `"priceHistory":{"historyItems":`
	i := strings.Index(f, marker)
	if i < 0 {
		return nil, nil // no history (e.g. never had a price)
	}
	var ph struct {
		HistoryItems []struct {
			Date             string  `json:"date"`
			Price            flexInt `json:"price"` // öre
			IsPaidMembership bool    `json:"isPaidMembership"`
		} `json:"historyItems"`
	}
	if err := json.NewDecoder(strings.NewReader(f[i+len(`"priceHistory":`):])).Decode(&ph); err != nil {
		return nil, fmt.Errorf("decode priceHistory: %w", err)
	}
	var out []histItem
	for _, it := range ph.HistoryItems {
		t, err := time.Parse(time.RFC3339, it.Date)
		if err != nil || it.Price <= 0 || it.IsPaidMembership {
			continue
		}
		out = append(out, histItem{t.Unix(), int64(it.Price) / 100})
	}
	return out, nil
}

// histTargets picks, for every capacity or GPU chip shown in a "cheapest"
// chart, the perGroup products with the lowest price in their latest scan.
func histTargets(db *sql.DB, perGroup int) ([]int64, error) {
	rows, err := db.Query(`
		WITH latest AS (
		  SELECT o.product_id, o.price, ROW_NUMBER() OVER (PARTITION BY o.product_id ORDER BY r.ts DESC) AS rn
		  FROM obs o JOIN runs r ON r.id = o.run_id)
		SELECT p.id, p.cat, p.name, COALESCE(p.chip,''), COALESCE(p.cap_gb,0), COALESCE(p.variant,''), l.price
		FROM products p JOIN latest l ON l.product_id = p.id AND l.rn = 1
		ORDER BY l.price`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	count := map[string]int{}
	var ids []int64
	for rows.Next() {
		var id int64
		var cat, name, chip, variant string
		var capGB, price float64
		if err := rows.Scan(&id, &cat, &name, &chip, &capGB, &variant, &price); err != nil {
			return nil, err
		}
		key := groupKey(cat, name, chip, capGB, variant)
		if key == "" || count[cat+key] >= perGroup {
			continue
		}
		count[cat+key]++
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func groupKey(cat, name, chip string, capGB float64, variant string) string {
	cfg, ok := categoryByKey[cat]
	if !ok {
		return ""
	}
	return cheapestKey(cfg, name, chip, capGB, variant)
}

// fetchHistory downloads the history of every target product not fetched yet.
// It can be interrupted and run again; it carries on where it stopped.
func fetchHistory(ctx context.Context, db *sql.DB, perGroup int) error {
	if _, err := db.Exec(histSchema); err != nil {
		return err
	}
	ids, err := histTargets(db, perGroup)
	if err != nil {
		return err
	}
	done := map[int64]bool{}
	rows, err := db.Query("SELECT product_id FROM hist_done")
	if err != nil {
		return err
	}
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		done[id] = true
	}
	rows.Close()
	var todo []int64
	for _, id := range ids {
		if !done[id] {
			todo = append(todo, id)
		}
	}
	log.Printf("history: %d target products, %d to fetch (~%s)", len(ids), len(todo),
		(time.Duration(len(todo)) * (requestDelay + 600*time.Millisecond)).Round(time.Minute))

	failed := 0
	for n, id := range todo {
		if n > 0 {
			if err := sleepCtx(ctx, requestDelay+time.Duration(rand.Int64N(int64(time.Second)))); err != nil {
				return err
			}
		}
		html, err := fetch(ctx, baseURL+"/produkt.php?p="+strconv.FormatInt(id, 10))
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			log.Printf("  %d: %v", id, err)
			if failed++; failed > 20 {
				return errors.New("too many failures, stopping")
			}
			continue
		}
		items, err := parseHistory(html)
		if err != nil {
			return fmt.Errorf("product %d: %w", id, err) // the format changed: stop, don't hammer
		}
		if err := saveHistory(db, id, items); err != nil {
			return err
		}
		if (n+1)%25 == 0 || n == len(todo)-1 {
			log.Printf("  %d/%d", n+1, len(todo))
		}
	}
	return nil
}

func saveHistory(db *sql.DB, id int64, items []histItem) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, it := range items {
		if _, err := tx.Exec("INSERT OR REPLACE INTO hist VALUES(?,?,?)", id, it.TS, it.Price); err != nil {
			return err
		}
	}
	if _, err := tx.Exec("INSERT OR REPLACE INTO hist_done VALUES(?,?,?)", id, time.Now().Unix(), len(items)); err != nil {
		return err
	}
	return tx.Commit()
}

// computeHistPoints turns the stored history into one value per group and day
// (taken at noon local time) for the days before each category's first scan.
func computeHistPoints(db *sql.DB) error {
	if _, err := db.Exec(histSchema); err != nil {
		return err
	}
	rows, err := db.Query(`SELECT h.product_id, h.ts, h.price, p.cat, p.name, COALESCE(p.chip,''), COALESCE(p.cap_gb,0), COALESCE(p.variant,'')
		FROM hist h JOIN products p ON p.id = h.product_id ORDER BY h.product_id, h.ts`)
	if err != nil {
		return err
	}
	type prod struct {
		cat, key string
		items    []histItem
	}
	prods := map[int64]*prod{}
	for rows.Next() {
		var id, ts, price int64
		var cat, name, chip, variant string
		var capGB float64
		if err := rows.Scan(&id, &ts, &price, &cat, &name, &chip, &capGB, &variant); err != nil {
			rows.Close()
			return err
		}
		p := prods[id]
		if p == nil {
			p = &prod{cat: cat, key: groupKey(cat, name, chip, capGB, variant)}
			prods[id] = p
		}
		p.items = append(p.items, histItem{ts, price})
	}
	rows.Close()

	// Clean each product's history:
	//  - drop entries below half its own median (one-day typos, 431 kr for a
	//    drive that otherwise costs 2,100 kr);
	//  - drop the product when its last entry doesn't match what our latest
	//    scan saw. The history only logs price changes, not offers vanishing,
	//    so a stale entry can otherwise linger as a fake low for months.
	latest := map[int64]float64{}
	lrows, err := db.Query(`SELECT o.product_id, o.price FROM obs o
		JOIN (SELECT product_id, MAX(run_id) AS run_id FROM obs GROUP BY product_id) l
		ON l.product_id = o.product_id AND l.run_id = o.run_id`)
	if err != nil {
		return err
	}
	for lrows.Next() {
		var id int64
		var price float64
		lrows.Scan(&id, &price)
		latest[id] = price
	}
	lrows.Close()
	for id, p := range prods {
		prices := make([]float64, len(p.items))
		for i, it := range p.items {
			prices[i] = float64(it.Price)
		}
		med := percentile(prices, 0.5)
		kept := p.items[:0]
		for _, it := range p.items {
			if float64(it.Price) >= 0.5*med {
				kept = append(kept, it)
			}
		}
		p.items = kept
		now, ok := latest[id]
		if len(kept) == 0 || !ok {
			delete(prods, id)
			continue
		}
		if r := float64(kept[len(kept)-1].Price) / now; r < 0.8 || r > 1.25 {
			delete(prods, id)
		}
	}

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec("DELETE FROM hist_points"); err != nil {
		return err
	}
	for _, cfg := range categories {
		var firstScan sql.NullInt64
		if err := tx.QueryRow(`SELECT MIN(r.ts) FROM points p JOIN runs r ON r.id = p.run_id
			WHERE p.cat = ? AND p.key = 'index'`, cfg.Key).Scan(&firstScan); err != nil {
			return err
		}
		var mine []*prod
		start := int64(0)
		for _, p := range prods {
			if p.cat == cfg.Key && p.key != "" && len(p.items) > 0 {
				mine = append(mine, p)
				if start == 0 || p.items[0].TS < start {
					start = p.items[0].TS
				}
			}
		}
		if !firstScan.Valid || len(mine) == 0 {
			continue
		}
		t0 := time.Unix(start, 0).In(time.Local)
		day := time.Date(t0.Year(), t0.Month(), t0.Day(), 12, 0, 0, 0, time.Local)
		if day.Unix() < start {
			day = day.AddDate(0, 0, 1)
		}
		n := 0
		for ; day.Unix() < firstScan.Int64; day = day.AddDate(0, 0, 1) {
			t := day.Unix()
			groups := map[string][]float64{}
			for _, p := range mine {
				// the price in effect at t: the last change at or before it
				k := sort.Search(len(p.items), func(i int) bool { return p.items[i].TS > t }) - 1
				if k >= 0 {
					groups[p.key] = append(groups[p.key], float64(p.items[k].Price))
				}
			}
			for key, prices := range groups {
				v := plausibleMin(prices)
				if _, err := tx.Exec("INSERT INTO hist_points VALUES(?,?,?,?)", cfg.Key, t, key, v); err != nil {
					return err
				}
				n++
			}
		}
		log.Printf("history: %s: %d daily values from %d products", cfg.Key, n, len(mine))
	}
	return tx.Commit()
}

// loadHistPoints returns cat -> key -> ts -> value.
func loadHistPoints(db *sql.DB) (map[string]map[string]map[int64]float64, error) {
	out := map[string]map[string]map[int64]float64{}
	rows, err := db.Query("SELECT cat, key, ts, value FROM hist_points")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var cat, key string
		var ts int64
		var v float64
		if err := rows.Scan(&cat, &key, &ts, &v); err != nil {
			return nil, err
		}
		if out[cat] == nil {
			out[cat] = map[string]map[int64]float64{}
		}
		if out[cat][key] == nil {
			out[cat][key] = map[int64]float64{}
		}
		out[cat][key][ts] = v
	}
	return out, rows.Err()
}
