# ai-prices

"Should I buy now?": a site that tracks Swedish prices for DDR5 and DDR4 RAM,
M.2 SSDs, hard drives, and NVIDIA and AMD graphics cards, and shows whether
they're trending down.

Prices come from [Prisjakt](https://www.prisjakt.nu) category listings, scanned
twice a day.

## Stack

- **Go** (standard library `net/http`): one binary that serves the site and runs the scraper.
- **SQLite** ([modernc.org/sqlite](https://modernc.org/sqlite), pure Go, no cgo).
- **uPlot** for the charts (vendored in `web/static/`), plain JS, no build step.
- **Docker**, reached through the Cloudflare tunnel on this host.

## How it works

1. At the hours in `SCRAPE_HOURS` (default 07 and 19, Europe/Stockholm, plus up
   to 15 minutes of jitter) the server walks every listing page of six Prisjakt
   categories, about 95 pages with 1.5–2.5 s between requests. If the last
   scan is older than one interval when the server starts, it scans right away.
2. Each page embeds its product list as `window.__REACT_QUERY_STATE__`. The
   scraper reads it and stores every priced product in `obs`, one row per product per scan.
3. After each scan, the summary values the site shows are computed once and
   stored in `points`:
   - **Price index:** follows the same products from one scan to the next
     (geometric mean of price changes, clipped to ×0.5–×2), chained from 100.
     New or discontinued products don't move it.
   - **kr/GB or kr/TB:** median and 10th percentile over in-stock products
     sold by 2+ shops.
   - **Cheapest in stock:** per capacity (RAM, HDD), per capacity and PCIe
     version (M.2), or per GPU chip and VRAM ("RTX 5060 Ti 16GB"). The GPU chip
     is read from the product name, because Prisjakt's `Grafikprocessor` field
     is wrong for some cards.
4. `GET /api/data` serves those series. The verdict (Falling / Rising / Steady)
   is the slope of the index over the last 14 days, with ±0.5% per week as the
   threshold. It needs at least two days of scans.

## Backfilled history

The cheapest-in-stock charts also reach back about three months before the
first scan. Each Prisjakt product page embeds three months of that product's
lowest price, with one entry per price change. `-history N` fetches the pages of the N
currently cheapest products per chart line, stores the entries in `hist`, and
turns them into one value per day (at noon) in `hist_points`. Those days use
the lowest price whatever the stock status, and the charts say so. The price
index and kr/GB charts only use real scans.

```sh
docker exec ai-prices ./ai-prices -history 12 && docker restart ai-prices
```

It takes about 20 minutes and can be interrupted. Running it again fetches only
products it hasn't fetched yet.

## Project layout

```
main.go          server, routes, scheduler, flags
scrape.go        fetching and parsing Prisjakt listing pages
history.go       backfill from product-page price history
store.go         SQLite schema, saving scans, computing per-scan points
api.go           category config and the /api/data response
web/             index.html + static/ (app.js, style.css, uPlot)
data/            prices.db (mounted volume, not in the image)
```

Categories, capacities and GPU generations are configured in `categories`
in `api.go`.

## Running

```sh
docker compose up -d --build     # http://localhost:5090
docker logs -f ai-prices         # scan progress
```

Cloudflare tunnel: add a public hostname for the tunnel in the Zero Trust
dashboard (Networks → Tunnels → this tunnel → Public hostname) pointing to
`http://localhost:5090`.

Locally without Docker: `go run .` (uses `data/prices.db`, listens on `:5090`).

| Variable       | Default            | Purpose                          |
| -------------- | ------------------ | -------------------------------- |
| `ADDR`         | `:5090`            | Listen address                   |
| `DB_PATH`      | `data/prices.db`   | SQLite file                      |
| `SCRAPE_HOURS` | `7,19`             | Local hours to scan              |
| `TZ`           | `Europe/Stockholm` | Time zone for the schedule       |

Flags: `-scrape` runs one scan and exits. `-recompute` rebuilds every point from
the raw observations (use after changing a formula), then exits. With Docker:
`docker exec ai-prices ./ai-prices -recompute && docker restart ai-prices`.

## Tests

```sh
go test ./...
PJ_PAGE=saved-category-page.html go test -run Listing -v      # parse a real listing
PJ_PRODUCT=saved-product-page.html go test -run History -v    # parse a real product page
```

If Prisjakt changes its page format, scans log `no __REACT_QUERY_STATE__` or a
decode error, and the site keeps showing the last good data.
