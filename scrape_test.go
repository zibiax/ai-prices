package main

import (
	"os"
	"testing"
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
