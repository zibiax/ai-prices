package main

// SQLite storage. Raw observations go in obs; after every scan the summary
// numbers the site shows are computed once and saved in points.

import (
	"database/sql"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS runs(id INTEGER PRIMARY KEY, ts INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS run_cats(run_id INTEGER, cat TEXT, expected INTEGER, got INTEGER,
  PRIMARY KEY(run_id, cat)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS products(id INTEGER PRIMARY KEY, cat TEXT, name TEXT, chip TEXT, cap_gb REAL, form TEXT);
CREATE TABLE IF NOT EXISTS obs(run_id INTEGER, product_id INTEGER, price INTEGER, price_ship INTEGER,
  stores INTEGER, stock TEXT, PRIMARY KEY(run_id, product_id)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS points(run_id INTEGER, cat TEXT, key TEXT, value REAL,
  PRIMARY KEY(cat, run_id, key)) WITHOUT ROWID;
`

func openDB(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		return nil, err
	}
	return db, nil
}

func newRun(db *sql.DB, ts int64) (int64, error) {
	res, err := db.Exec("INSERT INTO runs(ts) VALUES(?)", ts)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func saveCategory(db *sql.DB, runID int64, cat string, total int, prods []Product) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	up, err := tx.Prepare(`INSERT INTO products(id,cat,name,chip,cap_gb,form) VALUES(?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET name=excluded.name, chip=COALESCE(excluded.chip,chip),
		cap_gb=COALESCE(excluded.cap_gb,cap_gb), form=COALESCE(excluded.form,form)`)
	if err != nil {
		return err
	}
	ob, err := tx.Prepare("INSERT OR REPLACE INTO obs VALUES(?,?,?,?,?,?)")
	if err != nil {
		return err
	}
	for _, p := range prods {
		if _, err := up.Exec(p.ID, cat, p.Name, nullStr(p.Chip), nullF(p.CapGB), nullStr(p.Form)); err != nil {
			return err
		}
		if p.Price > 0 && p.Stores > 0 {
			if _, err := ob.Exec(runID, p.ID, p.Price, nullI(p.PriceShip), p.Stores, p.Stock); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec("INSERT OR REPLACE INTO run_cats VALUES(?,?,?,?)", runID, cat, total, len(prods)); err != nil {
		return err
	}
	return tx.Commit()
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}
func nullF(f float64) any {
	if f == 0 {
		return nil
	}
	return f
}
func nullI(i int64) any {
	if i == 0 {
		return nil
	}
	return i
}

// ---- per-run summary points

type obsRow struct {
	price  float64
	stores int
	stock  string
	chip   string
	capGB  float64
}

func loadObs(db *sql.DB, runID int64, cat string) (map[int64]obsRow, error) {
	rows, err := db.Query(`SELECT o.product_id, o.price, o.stores, o.stock, COALESCE(p.chip,''), COALESCE(p.cap_gb,0)
		FROM obs o JOIN products p ON p.id = o.product_id WHERE o.run_id = ? AND p.cat = ?`, runID, cat)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[int64]obsRow{}
	for rows.Next() {
		var id int64
		var r obsRow
		var stock sql.NullString
		if err := rows.Scan(&id, &r.price, &r.stores, &stock, &r.chip, &r.capGB); err != nil {
			return nil, err
		}
		r.stock = stock.String
		m[id] = r
	}
	return m, rows.Err()
}

var chipPrefix = regexp.MustCompile(`^(NVIDIA GeForce|AMD Radeon|NVIDIA|AMD)\s+`)

func chipShort(c string) string { return strings.TrimSpace(chipPrefix.ReplaceAllString(c, "")) }

func percentile(xs []float64, q float64) float64 {
	sort.Float64s(xs)
	k := float64(len(xs)-1) * q
	f := int(math.Floor(k))
	c := min(f+1, len(xs)-1)
	return xs[f] + (xs[c]-xs[f])*(k-float64(f))
}

// computePoints derives the summary values for every valid category of a run.
// Runs must be processed in time order: the price index chains on the previous run.
func computePoints(db *sql.DB, runID int64) error {
	rows, err := db.Query("SELECT cat FROM run_cats WHERE run_id = ? AND expected > 0 AND got >= 0.9 * expected", runID)
	if err != nil {
		return err
	}
	var cats []string
	for rows.Next() {
		var c string
		rows.Scan(&c)
		cats = append(cats, c)
	}
	rows.Close()

	for _, cat := range cats {
		cfg, ok := categoryByKey[cat]
		if !ok {
			continue
		}
		cur, err := loadObs(db, runID, cat)
		if err != nil {
			return err
		}
		pts := map[string]float64{"count": float64(len(cur))}

		// Price index: geometric mean of price ratios vs the previous valid run.
		index := 100.0
		var prevID int64
		var prevIndex float64
		err = db.QueryRow(`SELECT p.run_id, p.value FROM points p JOIN runs r ON r.id = p.run_id
			WHERE p.cat = ? AND p.key = 'index' AND r.ts < (SELECT ts FROM runs WHERE id = ?)
			ORDER BY r.ts DESC LIMIT 1`, cat, runID).Scan(&prevID, &prevIndex)
		if err == nil {
			prev, err := loadObs(db, prevID, cat)
			if err != nil {
				return err
			}
			var sum float64
			var n int
			for id, c := range cur {
				if p, ok := prev[id]; ok && p.price > 0 {
					sum += math.Log(math.Min(2, math.Max(0.5, c.price/p.price)))
					n++
				}
			}
			index = prevIndex
			if n > 0 {
				index = prevIndex * math.Exp(sum/float64(n))
			}
		} else if err != sql.ErrNoRows {
			return err
		}
		pts["index"] = index

		inStock := func(r obsRow) bool { return r.stock == "in_stock" }
		if cfg.Storage != nil {
			s := cfg.Storage
			var per []float64
			minBySize := map[float64]float64{}
			for _, r := range cur {
				if !inStock(r) || r.capGB <= 0 {
					continue
				}
				if r.stores >= 2 {
					per = append(per, r.price/(r.capGB/s.UnitGB))
				}
				if m, ok := minBySize[r.capGB]; !ok || r.price < m {
					minBySize[r.capGB] = r.price
				}
			}
			if len(per) > 0 {
				pts["unit:median"] = percentile(per, 0.5)
				pts["unit:p10"] = percentile(per, 0.1)
			}
			for _, size := range s.Sizes {
				if v, ok := minBySize[size]; ok {
					pts[fmt.Sprintf("size:%g", size)] = v
				}
			}
		} else {
			minByChip := map[string]float64{}
			for _, r := range cur {
				if !inStock(r) || r.chip == "" {
					continue
				}
				c := chipShort(r.chip)
				if m, ok := minByChip[c]; !ok || r.price < m {
					minByChip[c] = r.price
				}
			}
			for c, v := range minByChip {
				pts["chip:"+c] = v
			}
		}

		tx, err := db.Begin()
		if err != nil {
			return err
		}
		tx.Exec("DELETE FROM points WHERE run_id = ? AND cat = ?", runID, cat)
		for k, v := range pts {
			if _, err := tx.Exec("INSERT INTO points VALUES(?,?,?,?)", runID, cat, k, v); err != nil {
				tx.Rollback()
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// backfillPoints computes points for runs that don't have them yet (or for
// every run when all is true, e.g. after changing a formula).
func backfillPoints(db *sql.DB, all bool) error {
	if all {
		if _, err := db.Exec("DELETE FROM points"); err != nil {
			return err
		}
	}
	rows, err := db.Query(`SELECT id FROM runs WHERE id NOT IN (SELECT DISTINCT run_id FROM points) ORDER BY ts`)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	for _, id := range ids {
		if err := computePoints(db, id); err != nil {
			return fmt.Errorf("run %d: %w", id, err)
		}
	}
	return nil
}
