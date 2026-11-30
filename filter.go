package main

import (
	"cmp"
	"net/url"
	"slices"
	"strings"
)

// listFilter is the home page's filter and sort, read from the query string
// (?show=free|paid&max=50&sort=price_asc|price_desc&category=Books&tag=programming)
// so a filtered view can be bookmarked or shared. Unknown values are ignored.
type listFilter struct {
	Show       string   // "", "free" or "paid"
	Max        string   // as typed; "" = no limit
	Sort       string   // "" (newest), "price_asc" or "price_desc"
	Category   string   // "" = any; otherwise one of the categories
	Tags       []string // items must have all of these
	maxCents   int64    // -1 = no limit
	categories []string
}

const maxFilterTags = 5

func parseListFilter(q url.Values, categories []string) listFilter {
	f := listFilter{Show: q.Get("show"), Max: strings.TrimSpace(q.Get("max")), Sort: q.Get("sort"), maxCents: -1,
		Category: strings.TrimSpace(q.Get("category")), categories: categories}
	// A configured category matches in any case; anything else (a category
	// since dropped from the list but still on some items) matches exactly.
	if c := canonicalCategory(categories, f.Category); c != "" {
		f.Category = c
	}
	if f.Show != "free" && f.Show != "paid" {
		f.Show = ""
	}
	if f.Sort != "price_asc" && f.Sort != "price_desc" {
		f.Sort = ""
	}
	if f.Max != "" {
		if c, err := parsePrice(f.Max); err == nil {
			f.maxCents = c
		} else {
			f.Max = ""
		}
	}
	for _, t := range q["tag"] {
		if t = normalizeTag(t); t != "" && !slices.Contains(f.Tags, t) && len(f.Tags) < maxFilterTags {
			f.Tags = append(f.Tags, t)
		}
	}
	slices.Sort(f.Tags)
	return f
}

func (f listFilter) active() bool {
	return f.Show != "" || f.Max != "" || f.Sort != "" || f.Category != "" || len(f.Tags) > 0
}

// narrowing reports whether the filter hides any items (sorting doesn't).
func (f listFilter) Narrowing() bool {
	return f.Show != "" || f.Max != "" || f.Category != "" || len(f.Tags) > 0
}

// matchesPrice is the price part of the filter.
func (f listFilter) matchesPrice(it *Item) bool {
	switch {
	case f.Show == "free" && it.PriceCents != 0,
		f.Show == "paid" && it.PriceCents == 0,
		f.maxCents >= 0 && it.PriceCents > f.maxCents:
		return false
	}
	return true
}

func (f listFilter) matches(it *Item) bool {
	if !f.matchesPrice(it) || (f.Category != "" && displayCategory(f.categories, it.Category) != f.Category) {
		return false
	}
	for _, t := range f.Tags {
		if !slices.Contains(it.Tags, t) {
			return false
		}
	}
	return true
}

// apply filters items and, when asked, sorts them by price. The sort is
// stable, so items with the same price keep their newest-first order.
func (f listFilter) apply(items []*Item) []*Item {
	out := items[:0:0]
	for _, it := range items {
		if f.matches(it) {
			out = append(out, it)
		}
	}
	switch f.Sort {
	case "price_asc":
		slices.SortStableFunc(out, func(a, b *Item) int { return cmp.Compare(a.PriceCents, b.PriceCents) })
	case "price_desc":
		slices.SortStableFunc(out, func(a, b *Item) int { return cmp.Compare(b.PriceCents, a.PriceCents) })
	}
	return out
}

// query is the filter as a query string, for links.
func (f listFilter) query() url.Values {
	q := url.Values{}
	for k, v := range map[string]string{"show": f.Show, "max": f.Max, "sort": f.Sort, "category": f.Category} {
		if v != "" {
			q.Set(k, v)
		}
	}
	for _, t := range f.Tags {
		q.Add("tag", t)
	}
	return q
}

func (f listFilter) url() string {
	if q := f.query().Encode(); q != "" {
		return "/?" + q
	}
	return "/"
}

type facet struct {
	Name   string
	Count  int
	Active bool
	URL    string // the filter with this facet toggled
}

// categoryFacets counts items per category among those matching the price
// part of the filter, so the select only offers categories with something
// in them (plus the selected one).
func (f listFilter) categoryFacets(items []*Item, categories []string) []facet {
	counts := map[string]int{}
	for _, it := range items {
		if it.Category != "" && f.matchesPrice(it) {
			counts[displayCategory(categories, it.Category)]++
		}
	}
	var out []facet
	for _, c := range categories {
		if counts[c] > 0 || c == f.Category {
			out = append(out, facet{Name: c, Count: counts[c], Active: c == f.Category})
		}
	}
	// Categories no longer configured but still on items (set by hand) come last.
	var extra []string
	for c := range counts {
		if !slices.Contains(categories, c) {
			extra = append(extra, c)
		}
	}
	if f.Category != "" && !slices.Contains(categories, f.Category) && counts[f.Category] == 0 {
		extra = append(extra, f.Category) // still selected, even with nothing left in it
	}
	slices.Sort(extra)
	for _, c := range extra {
		out = append(out, facet{Name: c, Count: counts[c], Active: c == f.Category})
	}
	return out
}

// tagFacets lists the most common tags among the items the current filter
// shows (the selected tags first), each linking to the filter with that tag
// added or removed.
func (f listFilter) tagFacets(shown []*Item, limit int) []facet {
	counts := map[string]int{}
	for _, it := range shown {
		for _, t := range it.Tags {
			counts[t]++
		}
	}
	var out []facet
	for _, t := range f.Tags {
		g := f
		g.Tags = slices.DeleteFunc(slices.Clone(f.Tags), func(x string) bool { return x == t })
		out = append(out, facet{Name: t, Count: counts[t], Active: true, URL: g.url()})
	}
	var rest []facet
	for t, n := range counts {
		if !slices.Contains(f.Tags, t) {
			rest = append(rest, facet{Name: t, Count: n})
		}
	}
	slices.SortFunc(rest, func(a, b facet) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Name, b.Name))
	})
	for _, r := range rest {
		if len(out) >= limit || len(f.Tags) >= maxFilterTags {
			break
		}
		g := f
		g.Tags = append(slices.Clone(f.Tags), r.Name)
		slices.Sort(g.Tags)
		r.URL = g.url()
		out = append(out, r)
	}
	return out
}
