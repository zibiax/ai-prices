package main

// Category config and the /api/data response built from the points table.

import (
	"database/sql"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type StorageCfg struct {
	Unit     string    // "GB" or "TB" for the kr-per-unit chart
	UnitGB   float64   // GB in one unit
	Sizes    []float64 // capacities (GB) for "cheapest by capacity"
	SizeUnit string    // label sizes in GB or TB
	Spot     float64   // headline capacity
}

type GPUGen struct {
	Label string
	Re    *regexp.Regexp
}

type Category struct {
	Key, Label, Path string
	Storage          *StorageCfg
	Gens             []GPUGen
	SpotChip         string
}

var categories = []Category{
	{Key: "ddr5", Label: "DDR5 RAM", Path: "/c/ram-minne?1171=37753",
		Storage: &StorageCfg{"GB", 1, []float64{16, 32, 48, 64, 96, 128}, "GB", 32}},
	{Key: "ddr4", Label: "DDR4 RAM", Path: "/c/ram-minne?1171=26252",
		Storage: &StorageCfg{"GB", 1, []float64{8, 16, 32, 64, 128}, "GB", 32}},
	{Key: "m2ssd", Label: "M.2 SSD", Path: "/c/intern-ssd?775=24843",
		Storage: &StorageCfg{"TB", 1000, []float64{500, 1000, 2000, 4000, 8000}, "TB", 2000}},
	{Key: "hdd", Label: "Hard drives", Path: "/c/interna-harddiskar",
		Storage: &StorageCfg{"TB", 1000, []float64{4000, 8000, 12000, 16000, 20000, 24000}, "TB", 8000}},
	{Key: "nvidia", Label: "NVIDIA GPUs", Path: "/c/grafikkort?103551=36436", SpotChip: "RTX 5070",
		Gens: []GPUGen{
			{"RTX 50 series", regexp.MustCompile(`RTX 50\d0`)},
			{"RTX 40 series", regexp.MustCompile(`RTX 40\d0`)},
			{"RTX 30 series", regexp.MustCompile(`RTX 30\d0`)},
		}},
	{Key: "amd", Label: "AMD GPUs", Path: "/c/grafikkort?103551=36437", SpotChip: "RX 9070 XT",
		Gens: []GPUGen{
			{"RX 9000 series", regexp.MustCompile(`RX 9\d{3}`)},
			{"RX 7000 series", regexp.MustCompile(`RX 7\d{3}`)},
			{"RX 6000 series", regexp.MustCompile(`RX 6\d{3}`)},
		}},
}

var categoryByKey = func() map[string]Category {
	m := map[string]Category{}
	for _, c := range categories {
		m[c.Key] = c
	}
	return m
}()

const (
	maxSeries = 6 // the validated chart palette has 6 colours
	trendDays = 14
)

// ---- response shape

type Chart struct {
	Title  string       `json:"title"`
	Fmt    string       `json:"fmt"`
	Names  []string     `json:"names"`
	Values [][]*float64 `json:"values"`
}

type Spot struct {
	Label string   `json:"label"`
	Value *float64 `json:"value"`
}

type CatData struct {
	Key      string              `json:"key"`
	Label    string              `json:"label"`
	TS       []int64             `json:"ts"`
	Index    []float64           `json:"index"`
	Trend    *float64            `json:"trend"`
	D7       *float64            `json:"d7"`
	D30      *float64            `json:"d30"`
	Count    int                 `json:"count"`
	Unit     string              `json:"unit,omitempty"`
	Headline map[string]*float64 `json:"headline,omitempty"`
	Spot     *Spot               `json:"spot,omitempty"`
	Charts   []Chart             `json:"charts"`
}

type APIData struct {
	Generated  int64     `json:"generated"`
	LastScan   int64     `json:"lastScan"`
	NextScan   int64     `json:"nextScan,omitempty"`
	Categories []CatData `json:"categories"`
}

func sizeLabel(gb float64, unit string) string {
	if unit == "TB" && gb >= 1000 {
		return strconv.FormatFloat(gb/1000, 'g', -1, 64) + " TB"
	}
	return strconv.FormatFloat(gb, 'g', -1, 64) + " GB"
}

func round(v float64, d int) float64 {
	p := math.Pow(10, float64(d))
	return math.Round(v*p) / p
}

func ptr(v float64) *float64 { return &v }

func trend(ts []int64, idx []float64) *float64 {
	if len(ts) < 3 {
		return nil
	}
	cut := ts[len(ts)-1] - trendDays*86400
	var xs, ys []float64
	for i := range ts {
		if ts[i] >= cut {
			xs = append(xs, float64(ts[i]))
			ys = append(ys, math.Log(idx[i]))
		}
	}
	if len(xs) < 3 || xs[len(xs)-1]-xs[0] < 2*86400 {
		return nil
	}
	var mx, my float64
	for i := range xs {
		mx += xs[i]
		my += ys[i]
	}
	mx /= float64(len(xs))
	my /= float64(len(xs))
	var num, den float64
	for i := range xs {
		num += (xs[i] - mx) * (ys[i] - my)
		den += (xs[i] - mx) * (xs[i] - mx)
	}
	return ptr(round((math.Exp(num/den*7*86400)-1)*100, 2))
}

func changeSince(ts []int64, idx []float64, days int64) *float64 {
	n := len(ts)
	if n < 2 {
		return nil
	}
	target := ts[n-1] - days*86400
	if float64(ts[0]) > float64(target)+0.5*float64(days*86400) {
		return nil // not enough history yet
	}
	best := 0
	for i := range ts {
		if abs64(ts[i]-target) < abs64(ts[best]-target) {
			best = i
		}
	}
	return ptr(round((idx[n-1]/idx[best]-1)*100, 2))
}

func abs64(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}

var digitsRe = regexp.MustCompile(`\D`)

func buildAPIData(db *sql.DB) (*APIData, error) {
	rows, err := db.Query(`SELECT p.cat, r.ts, p.key, p.value FROM points p JOIN runs r ON r.id = p.run_id ORDER BY r.ts`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type catPts struct {
		ts   []int64
		vals map[string]map[int64]float64 // key -> ts -> value
	}
	byCat := map[string]*catPts{}
	for rows.Next() {
		var cat, key string
		var ts int64
		var v float64
		if err := rows.Scan(&cat, &ts, &key, &v); err != nil {
			return nil, err
		}
		cp := byCat[cat]
		if cp == nil {
			cp = &catPts{vals: map[string]map[int64]float64{}}
			byCat[cat] = cp
		}
		if key == "index" {
			cp.ts = append(cp.ts, ts)
		}
		if cp.vals[key] == nil {
			cp.vals[key] = map[int64]float64{}
		}
		cp.vals[key][ts] = v
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := &APIData{Generated: time.Now().Unix(), Categories: []CatData{}}
	for _, cfg := range categories {
		cp := byCat[cfg.Key]
		if cp == nil || len(cp.ts) == 0 {
			continue
		}
		ts := cp.ts
		last := ts[len(ts)-1]
		out.LastScan = max(out.LastScan, last)
		series := func(key string, digits int) []*float64 {
			s := make([]*float64, len(ts))
			for i, t := range ts {
				if v, ok := cp.vals[key][t]; ok {
					s[i] = ptr(round(v, digits))
				}
			}
			return s
		}
		latest := func(key string) *float64 {
			if v, ok := cp.vals[key][last]; ok {
				return ptr(round(v, 1))
			}
			return nil
		}
		hasAny := func(s []*float64) bool {
			for _, v := range s {
				if v != nil {
					return true
				}
			}
			return false
		}

		idx := make([]float64, len(ts))
		for i, t := range ts {
			idx[i] = round(cp.vals["index"][t], 3)
		}
		cd := CatData{Key: cfg.Key, Label: cfg.Label, TS: ts, Index: idx,
			Trend: trend(ts, idx), D7: changeSince(ts, idx, 7), D30: changeSince(ts, idx, 30),
			Count: int(cp.vals["count"][last]), Charts: []Chart{}}

		if s := cfg.Storage; s != nil {
			cd.Unit = s.Unit
			cd.Headline = map[string]*float64{"typical": latest("unit:median"), "cheap": latest("unit:p10")}
			cd.Charts = append(cd.Charts, Chart{
				Title: fmt.Sprintf("Price per %s (in stock, 2+ shops)", s.Unit), Fmt: "kr/" + s.Unit,
				Names:  []string{"Typical (median)", "Cheap end (10th pct)"},
				Values: [][]*float64{series("unit:median", 1), series("unit:p10", 1)}})
			ch := Chart{Title: "Cheapest in stock, by capacity", Fmt: "kr"}
			for _, size := range s.Sizes {
				key := fmt.Sprintf("size:%g", size)
				if v := series(key, 0); hasAny(v) {
					ch.Names = append(ch.Names, sizeLabel(size, s.SizeUnit))
					ch.Values = append(ch.Values, v)
				}
			}
			cd.Charts = append(cd.Charts, ch)
			cd.Spot = &Spot{Label: "Cheapest " + sizeLabel(s.Spot, s.SizeUnit) + " in stock",
				Value: latest(fmt.Sprintf("size:%g", s.Spot))}
		} else {
			// chips seen in the latest scan, grouped by generation
			var chips []string
			for key := range cp.vals {
				if c, ok := strings.CutPrefix(key, "chip:"); ok {
					if _, ok := cp.vals[key][last]; ok {
						chips = append(chips, c)
					}
				}
			}
			for _, g := range cfg.Gens {
				var gen []string
				for _, c := range chips {
					if g.Re.MatchString(c) {
						gen = append(gen, c)
					}
				}
				sort.Slice(gen, func(i, j int) bool {
					a, b := digitsRe.ReplaceAllString(gen[i], ""), digitsRe.ReplaceAllString(gen[j], "")
					if a != b {
						return a < b
					}
					return gen[i] < gen[j]
				})
				if len(gen) > maxSeries {
					gen = gen[len(gen)-maxSeries:] // keep the higher tiers
				}
				if len(gen) == 0 {
					continue
				}
				ch := Chart{Title: g.Label + ": cheapest card in stock", Fmt: "kr"}
				for _, c := range gen {
					ch.Names = append(ch.Names, c)
					ch.Values = append(ch.Values, series("chip:"+c, 0))
				}
				cd.Charts = append(cd.Charts, ch)
			}
			cd.Spot = &Spot{Label: "Cheapest " + cfg.SpotChip + " in stock", Value: latest("chip:" + cfg.SpotChip)}
		}
		out.Categories = append(out.Categories, cd)
	}
	return out, nil
}
