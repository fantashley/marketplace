package main

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// Items can have a price. Payment happens outside the app (cash, Venmo…);
// PAYMENT_NOTE tells people how. A price of 0 means free.

const maxPriceCents = 100_000_00 // $100,000: a typo guard, not a business rule

var errPrice = errors.New("Price should be a dollar amount like 80 or 79.99 (leave it blank for free).")

// parsePrice reads a price as typed in the form, or as the API's "price"
// field returns it: "", "free", "80", "$80", "79.99", "1,200". It returns
// cents. Floats are never involved, so 0.29 stays 29 cents.
func parsePrice(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" || strings.EqualFold(s, "free") {
		return 0, nil
	}
	whole, frac, hasFrac := strings.Cut(strings.TrimPrefix(s, "$"), ".")
	// Commas only as thousands separators ("1,200", "12,345,678"), never
	// in the cents, so "19,99" is an error rather than $1,999.
	if strings.Contains(whole, ",") {
		groups := strings.Split(whole, ",")
		if len(groups[0]) < 1 || len(groups[0]) > 3 {
			return 0, errPrice
		}
		for _, g := range groups[1:] {
			if len(g) != 3 {
				return 0, errPrice
			}
		}
		whole = strings.Join(groups, "")
	}
	if whole == "" && !hasFrac {
		return 0, errPrice
	}
	if hasFrac && (len(frac) == 0 || len(frac) > 2) {
		return 0, errPrice
	}
	for _, part := range []string{whole, frac} {
		for _, c := range part {
			if c < '0' || c > '9' {
				return 0, errPrice
			}
		}
	}
	if len(whole) > 9 { // well past the cap; keeps ParseInt from overflowing
		return 0, errPrice
	}
	var dollars int64
	if whole != "" {
		dollars, _ = strconv.ParseInt(whole, 10, 64)
	}
	cents := dollars * 100
	if hasFrac {
		f, _ := strconv.ParseInt(frac, 10, 64)
		if len(frac) == 1 {
			f *= 10
		}
		cents += f
	}
	if cents > maxPriceCents {
		return 0, errors.New("That price is too high. Check for a typo.")
	}
	return cents, nil
}

// formatPrice shows cents as "$80" or "$79.99", with thousands separators.
func formatPrice(cents int64) string {
	dollars := strconv.FormatInt(cents/100, 10)
	for i := len(dollars) - 3; i > 0; i -= 3 {
		dollars = dollars[:i] + "," + dollars[i:]
	}
	if cents%100 == 0 {
		return "$" + dollars
	}
	return fmt.Sprintf("$%s.%02d", dollars, cents%100)
}

// Price is the item's price for display: "Free", "$80" or "$79.99".
func (i *Item) Price() string {
	if i.PriceCents == 0 {
		return "Free"
	}
	return formatPrice(i.PriceCents)
}

// PriceInput is the price as the edit form shows it: blank when free.
func (i *Item) PriceInput() string {
	if i.PriceCents == 0 {
		return ""
	}
	return strings.TrimPrefix(formatPrice(i.PriceCents), "$")
}

func formatPriceOrFree(cents int64) string {
	if cents == 0 {
		return "free"
	}
	return formatPrice(cents)
}

// seenPrice is the price (in cents) the claim or enter form was showing,
// sent as a hidden "seen_price" field. A missing field means the page showed
// the item as free (pages from before prices existed have no field, and
// everything was free then). ok is false for an unreadable value, which
// callers refuse rather than skip the check.
func seenPrice(r *http.Request) (cents int64, ok bool) {
	v := r.FormValue("seen_price")
	if v == "" {
		return 0, true
	}
	c, err := strconv.ParseInt(v, 10, 64)
	return c, err == nil && c >= 0
}
