package main

import (
	"os"
	"testing"
	"time"
)

func TestCapacityGB(t *testing.T) {
	cases := []struct {
		text, name string
		want       float64
	}{
		{"32 GB", "", 32},
		{"1 TB", "", 1000},
		{"", "Lenovo DDR5 DIMM 16GB 2x16GB (x)", 32},
		{"", "Foo 2TB", 2000},
		{"", "No size here", 0},
	}
	for _, c := range cases {
		if got := capacityGB(c.text, c.name); got != c.want {
			t.Errorf("capacityGB(%q, %q) = %v, want %v", c.text, c.name, got, c.want)
		}
	}
}

func TestUnescapeJSString(t *testing.T) {
	got, err := unescapeJSString(`f\xF6r \"q\" å 😀 it\'s'rest`)
	if err != nil {
		t.Fatal(err)
	}
	if want := "för \"q\" å 😀 it's"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// PJ_PAGE=/path/to/saved/category.html go test -run Listing
func TestParseListingFile(t *testing.T) {
	path := os.Getenv("PJ_PAGE")
	if path == "" {
		t.Skip("set PJ_PAGE to a saved Prisjakt category page")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	total, prods, err := parseListing(string(b))
	if err != nil {
		t.Fatal(err)
	}
	if total == 0 || len(prods) == 0 {
		t.Fatalf("total=%d products=%d", total, len(prods))
	}
	for _, p := range prods[:3] {
		t.Logf("%+v", p)
	}
}

// PJ_PRODUCT=saved-product-page.html go test -run History -v
func TestParseHistoryFile(t *testing.T) {
	path := os.Getenv("PJ_PRODUCT")
	if path == "" {
		t.Skip("set PJ_PRODUCT to a saved Prisjakt product page")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	items, err := parseHistory(string(b))
	if err != nil {
		t.Fatal(err)
	}
	if len(items) == 0 {
		t.Fatal("no history items")
	}
	for _, it := range items {
		t.Logf("%s %d kr", time.Unix(it.TS, 0).Format("2006-01-02"), it.Price)
		if it.Price < 1 || it.Price > 1e6 {
			t.Errorf("implausible price %d", it.Price)
		}
	}
}

func TestVariants(t *testing.T) {
	for _, c := range []struct{ text, name, want string }{
		{"PCIe Gen4 x4 NVMe", "", "PCIe 4.0"},
		{"PCIe Gen5 x4 NVMe", "", "PCIe 5.0"},
		{"SATA III (6Gb/s)", "", "SATA"},
		{"", "Kingston NV3 M.2 2280 PCIe 4.0 NVMe 1TB", "PCIe 4.0"},
		{"", "Crucial P310 PCIe Gen4 NVMe 2280 M.2 SSD 2TB", "PCIe 4.0"},
		{"", "Silicon Power Gen3x4 P34A60 M.2 2280 SSD 2TB", "PCIe 3.0"},
		{"", "WD Black SN850X 2TB", ""},
	} {
		if got := ssdInterface(c.text, c.name); got != c.want {
			t.Errorf("ssdInterface(%q, %q) = %q, want %q", c.text, c.name, got, c.want)
		}
	}
	for _, c := range []struct{ text, name, want string }{
		{"16GB", "", "16GB"},
		{"", "Gigabyte Radeon RX 9060 XT Gaming OC 8GB", "8GB"},
		{"", "Asus GeForce RTX 5090", ""},
	} {
		if got := vram(c.text, c.name); got != c.want {
			t.Errorf("vram(%q, %q) = %q, want %q", c.text, c.name, got, c.want)
		}
	}
}

func TestGPUChip(t *testing.T) {
	for _, c := range []struct{ prop, name, want string }{
		{"NVIDIA GeForce RTX 5060", "Gigabyte GeForce RTX 5090 Aorus Stealth Ice 32GB", "RTX 5090"},
		{"AMD Radeon RX 7600", "XFX Radeon RX 7600 XT Speedster QICK309 Svart 16GB", "RX 7600 XT"},
		{"NVIDIA GeForce RTX 4070 Ti SUPER", "Asus GeForce RTX 4070 TI SUPER TUF 16GB", "RTX 4070 Ti Super"},
		{"AMD Radeon RX 7900 XTX", "Sapphire Radeon RX 7900 XTX Nitro+ 24GB", "RX 7900 XTX"},
		{"NVIDIA GeForce RTX 5070", "MSI GeForce RTX5070 Ventus 2X 12G", "RTX 5070"},
		{"AMD Radeon RX 9070 XT", "PowerColor Hellhound Spectral White 16GB", "RX 9070 XT"},
	} {
		if got := gpuChip(c.prop, c.name); got != c.want {
			t.Errorf("gpuChip(%q, %q) = %q, want %q", c.prop, c.name, got, c.want)
		}
	}
}

func TestPlausibleMin(t *testing.T) {
	if got := plausibleMin([]float64{99, 16812, 17990, 19500}); got != 16812 {
		t.Errorf("got %v, want 16812", got)
	}
	if got := plausibleMin([]float64{2999, 3168, 3300}); got != 2999 {
		t.Errorf("got %v, want 2999", got)
	}
	if got := plausibleMin([]float64{99}); got != 99 {
		t.Errorf("single price: got %v", got)
	}
}

func TestPlausibleMinKeepsRealDeal(t *testing.T) {
	// cheap SODIMM kit in a group of mostly premium kits
	prices := []float64{1265, 2370, 2459, 2517, 2570, 2660, 3200, 4300, 4500, 5200, 6100, 7000}
	if got := plausibleMin(prices); got != 1265 {
		t.Errorf("got %v, want 1265", got)
	}
}

func TestPlausibleMinSmallGroups(t *testing.T) {
	for _, c := range []struct {
		prices []float64
		want   float64
	}{
		{[]float64{99, 16812, 17990}, 16812},
		{[]float64{99, 16812, 17990, 18500, 19000, 21000, 25000}, 16812},
	} {
		if got := plausibleMin(c.prices); got != c.want {
			t.Errorf("plausibleMin(%v) = %v, want %v", c.prices, got, c.want)
		}
	}
}
