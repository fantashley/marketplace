package main

import (
	"database/sql"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParsePrice(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want int64
		ok   bool
	}{
		{"", 0, true}, {"  ", 0, true}, {"free", 0, true}, {"Free", 0, true},
		{"80", 8000, true}, {"$80", 8000, true}, {" $80 ", 8000, true},
		{"79.99", 7999, true}, {"79.9", 7990, true}, {".50", 50, true}, {"0.29", 29, true},
		{"1,200", 120000, true}, {"$1,200.50", 120050, true}, {"0", 0, true},
		{"100000", 10000000, true},
		{"100000.01", 0, false}, {"99999999999", 0, false},
		{"80.", 0, false}, {"79.999", 0, false}, {"-5", 0, false}, {"abc", 0, false},
		{"$", 0, false}, {".", 0, false}, {"1e3", 0, false}, {"8 0", 0, false},
		// Commas only as thousands separators, never in the cents.
		{"12,345", 1234500, true}, {"19,99", 0, false}, {"1.2,3", 0, false}, {"1,00", 0, false},
		{",100", 0, false}, {"1234,567", 0, false}, {"1,200.5,0", 0, false}, {"1,,200", 0, false},
	} {
		got, err := parsePrice(tc.in)
		if (err == nil) != tc.ok || got != tc.want {
			t.Errorf("parsePrice(%q) = %d, %v; want %d, ok=%v", tc.in, got, err, tc.want, tc.ok)
		}
	}
}

func TestFormatPrice(t *testing.T) {
	for cents, want := range map[int64]string{
		1: "$0.01", 50: "$0.50", 8000: "$80", 7999: "$79.99", 120000: "$1,200", 10000000: "$100,000", 123456789: "$1,234,567.89",
	} {
		if got := formatPrice(cents); got != want {
			t.Errorf("formatPrice(%d) = %q, want %q", cents, got, want)
		}
		// What the form shows parses back to the same price.
		it := &Item{PriceCents: cents}
		if back, err := parsePrice(it.PriceInput()); cents <= maxPriceCents && (err != nil || back != cents) {
			t.Errorf("PriceInput %q for %d parses back as %d, %v", it.PriceInput(), cents, back, err)
		}
	}
	if got := (&Item{}).Price(); got != "Free" {
		t.Errorf("free item Price() = %q", got)
	}
}

func TestPriceFilter(t *testing.T) {
	items := func() []*Item {
		// Newest first, as listItems returns them.
		return []*Item{{ID: 1, PriceCents: 5000}, {ID: 2}, {ID: 3, PriceCents: 2000}, {ID: 4, PriceCents: 5000}, {ID: 5}}
	}
	ids := func(its []*Item) (out []int64) {
		for _, it := range its {
			out = append(out, it.ID)
		}
		return
	}
	for _, tc := range []struct {
		query string
		want  []int64
	}{
		{"", []int64{1, 2, 3, 4, 5}},
		{"show=free", []int64{2, 5}},
		{"show=paid", []int64{1, 3, 4}},
		{"max=20", []int64{2, 3, 5}},
		{"max=$20&show=paid", []int64{3}},
		{"sort=price_asc", []int64{2, 5, 3, 1, 4}},  // ties keep newest-first order
		{"sort=price_desc", []int64{1, 4, 3, 2, 5}}, // ditto
		{"show=bogus&sort=bogus&max=abc", []int64{1, 2, 3, 4, 5}},
	} {
		q, _ := url.ParseQuery(tc.query)
		if got := ids(parseListFilter(q, defaultCategories).apply(items())); !equalIDs(got, tc.want) {
			t.Errorf("%q: got %v, want %v", tc.query, got, tc.want)
		}
	}
	// An invalid max is dropped rather than echoed back into the form.
	q, _ := url.ParseQuery("max=abc")
	if f := parseListFilter(q, defaultCategories); f.Max != "" || f.active() {
		t.Errorf("invalid max kept: %+v", f)
	}
}

func equalIDs(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestPricedItemFlow(t *testing.T) {
	e := newTestEnv(t)
	e.a.cfg.PaymentNote = "Venmo @ashley or cash at pickup"
	_, admin := e.user(adminEmail, "Admin")
	_, friend := e.user("friend@example.com", "Friend")

	// The admin form takes a price; a bad one is refused with a message.
	rec := e.doMultipart("/admin/items", admin, map[string]string{"title": "Monitor", "mode": "fcfs", "price": "79.9.9"})
	if !strings.HasPrefix(flash(rec), "Price should be") {
		t.Fatalf("bad price accepted: %q", flash(rec))
	}
	e.doMultipart("/admin/items", admin, map[string]string{"title": "Monitor", "mode": "fcfs", "price": "$80"})
	e.doMultipart("/admin/items", admin, map[string]string{"title": "Lamp", "mode": "fcfs"})
	var monitor, lamp int64
	e.a.db.QueryRow(`SELECT id FROM items WHERE title='Monitor'`).Scan(&monitor)
	e.a.db.QueryRow(`SELECT id FROM items WHERE title='Lamp'`).Scan(&lamp)
	if it := e.item(monitor); it.PriceCents != 8000 {
		t.Fatalf("monitor price %d", it.PriceCents)
	}
	if it := e.item(lamp); it.PriceCents != 0 {
		t.Fatalf("lamp price %d", it.PriceCents)
	}

	// Cards show the price or "Free", and the filter bar appears.
	home := e.do("GET", "/", friend, nil).Body.String()
	for _, want := range []string{`<span class="tag price">$80</span>`, `<span class="tag free">Free</span>`, `<form class="filters"`} {
		if !strings.Contains(home, want) {
			t.Errorf("home page is missing %s", want)
		}
	}
	if free := e.do("GET", "/?show=free", friend, nil).Body.String(); strings.Contains(free, ">Monitor<") || !strings.Contains(free, ">Lamp<") {
		t.Error("?show=free didn't filter out the priced item")
	}

	// The item page shows the price and how to pay.
	page := e.do("GET", itemURL(monitor), friend, nil).Body.String()
	if !strings.Contains(page, `<p class="price-line"><strong>$80</strong>`) || !strings.Contains(page, "Venmo @ashley or cash at pickup") {
		t.Error("item page is missing the price line or payment note")
	}

	// A first-come claimer (who gets no email) sees what to pay on the page.
	e.do("POST", itemURL(monitor)+"/claim", friend, url.Values{"seen_price": {"8000"}})
	page = e.do("GET", itemURL(monitor), friend, nil).Body.String()
	if !strings.Contains(page, "It's <strong>$80</strong>: Venmo @ashley or cash at pickup") {
		t.Error("winner box is missing the price and payment note")
	}

	// Someone given an item (or winning a lottery) gets it in their email.
	desk := e.exec(`INSERT INTO items(title, mode, status, price_cents, created_at) VALUES('Desk','pick','open',4500,?)`, time.Now().Unix())
	deskID, _ := desk.LastInsertId()
	e.do("POST", itemURL(deskID)+"/enter", friend, url.Values{"note": {"please"}, "seen_price": {"4500"}})
	var friendID int64
	e.a.db.QueryRow(`SELECT id FROM users WHERE email='friend@example.com'`).Scan(&friendID)
	e.do("POST", "/admin/items/"+itoa(deskID)+"/award", admin, url.Values{"user_id": {itoa(friendID)}})
	e.drain()
	var body string
	for _, m := range e.mailTo("friend@example.com") {
		if m.subject == "You got: Desk" {
			body = m.body
		}
	}
	if !strings.Contains(body, "Price: $45") || !strings.Contains(body, "How to pay: Venmo @ashley or cash at pickup") {
		t.Errorf("winner email is missing the price or payment note:\n%s", body)
	}

	// Editing keeps or changes the price like any other field.
	rec = e.doMultipart("/admin/items/"+itoa(lamp), admin, map[string]string{"title": "Lamp", "mode": "fcfs", "price": "12.50"})
	if rec.Code != 303 || e.item(lamp).PriceCents != 1250 {
		t.Fatalf("edit: status %d, price %d", rec.Code, e.item(lamp).PriceCents)
	}
}

func TestNewItemsEmailShowsPrices(t *testing.T) {
	e := newTestEnv(t)
	e.user("friend@example.com", "Friend")
	past := time.Now().Add(-time.Hour).Unix()
	e.exec(`INSERT INTO items(title, mode, status, price_cents, published_at, created_at) VALUES('Monitor','fcfs','open',8000,?,?)`, past, past)
	e.exec(`INSERT INTO items(title, mode, status, published_at, created_at) VALUES('Lamp','fcfs','open',?,?)`, past, past)
	e.a.sendNewItemDigest(time.Now())
	e.drain()
	mails := e.mailTo("friend@example.com")
	if len(mails) != 1 {
		t.Fatalf("got %d emails", len(mails))
	}
	if !strings.Contains(mails[0].body, "• Monitor\n  $80 · ") || !strings.Contains(mails[0].body, "• Lamp\n  Free · ") {
		t.Errorf("digest is missing prices:\n%s", mails[0].body)
	}
}

// Items that existed before prices were added come out free.
func TestMigrationMakesExistingItemsFree(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE items (id INTEGER PRIMARY KEY, title TEXT NOT NULL, description TEXT NOT NULL DEFAULT '', mode TEXT NOT NULL,
		lottery_ends_at INTEGER, lottery_secs INTEGER NOT NULL DEFAULT 0, status TEXT NOT NULL DEFAULT 'open', winner_id INTEGER, claimed_at INTEGER,
		picked_up INTEGER NOT NULL DEFAULT 0, handoff TEXT NOT NULL DEFAULT 'flexible', handoff_note TEXT NOT NULL DEFAULT '',
		available_from TEXT NOT NULL DEFAULT '', published_at INTEGER, notified INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL);
		INSERT INTO items(title, mode, created_at) VALUES('Old lamp', 'fcfs', 1);`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err = openDB(path)
	if err != nil {
		t.Fatalf("opening an old database: %v", err)
	}
	defer db.Close()
	var price int64
	if err := db.QueryRow(`SELECT price_cents FROM items WHERE title='Old lamp'`).Scan(&price); err != nil || price != 0 {
		t.Fatalf("price_cents = %d, %v", price, err)
	}
	if _, err := db.Exec(`UPDATE items SET price_cents=-1`); err == nil {
		t.Fatal("a negative price was stored")
	}
}

func TestSocketItemsCarryPrices(t *testing.T) {
	e, h := socketEnv(t)
	body, ct := multipartBody(t, map[string]string{"title": "Monitor", "mode": "fcfs", "price": "80"}, nil)
	j := decodeItem(t, serve(h, sockReq("POST", "/admin/items", uidp(agentUID), body, ct)))
	if j.Price != "$80" || j.PriceCents != 8000 {
		t.Fatalf("created: %+v", j)
	}
	// The GET form of the price can be sent straight back.
	form := url.Values{"title": {"Monitor"}, "mode": {"fcfs"}, "price": {j.Price}}
	rec := serve(h, sockReq("POST", "/admin/items/"+itoa(j.ID), uidp(agentUID), strings.NewReader(form.Encode()), "application/x-www-form-urlencoded"))
	if j2 := decodeItem(t, rec); j2.PriceCents != 8000 {
		t.Fatalf("round trip: %+v", j2)
	}
	_ = e
}

func TestPriceChangeRules(t *testing.T) {
	e := newTestEnv(t)
	_, admin := e.user(adminEmail, "Admin")
	friendID, friend := e.user("friend@example.com", "Friend")
	edit := func(id int64, price string) *httptest.ResponseRecorder {
		return e.doMultipart("/admin/items/"+itoa(id), admin, map[string]string{"title": "Desk", "mode": "pick", "price": price})
	}

	// Claimed: the price is fixed (an unchanged price still saves).
	res := e.exec(`INSERT INTO items(title, mode, status, price_cents, winner_id, claimed_at, created_at) VALUES('Desk','pick','claimed',4500,?,1,1)`, friendID)
	claimed, _ := res.LastInsertId()
	if rec := edit(claimed, "80"); !strings.Contains(flash(rec), "can't change") || e.item(claimed).PriceCents != 4500 {
		t.Fatalf("raised a claimed item's price: %q, %d", flash(rec), e.item(claimed).PriceCents)
	}
	if rec := edit(claimed, "45"); flash(rec) != "Saved." {
		t.Fatalf("unchanged price refused: %q", flash(rec))
	}

	// With people entered: the price may go down but not up.
	res = e.exec(`INSERT INTO items(title, mode, status, price_cents, created_at) VALUES('Desk','pick','open',4500,1)`)
	open, _ := res.LastInsertId()
	e.do("POST", itemURL(open)+"/enter", friend, url.Values{"note": {"me!"}, "seen_price": {"4500"}})
	if rec := edit(open, "80"); !strings.Contains(flash(rec), "not raise it") || e.item(open).PriceCents != 4500 {
		t.Fatalf("raised an entered item's price: %q, %d", flash(rec), e.item(open).PriceCents)
	}
	if rec := edit(open, "30"); flash(rec) != "Saved." || e.item(open).PriceCents != 3000 {
		t.Fatalf("lowering refused: %q, %d", flash(rec), e.item(open).PriceCents)
	}
}

func TestStalePageCantClaimAtANewPrice(t *testing.T) {
	e := newTestEnv(t)
	_, friend := e.user("friend@example.com", "Friend")
	res := e.exec(`INSERT INTO items(title, mode, status, price_cents, created_at) VALUES('Monitor','fcfs','open',8000,1)`)
	id, _ := res.LastInsertId()

	// The page showed it as free; it now costs $80.
	rec := e.do("POST", itemURL(id)+"/claim", friend, url.Values{"seen_price": {"0"}})
	if !strings.Contains(flash(rec), "price changed to $80") || e.item(id).Status != "open" {
		t.Fatalf("stale claim: %q, status %s", flash(rec), e.item(id).Status)
	}
	rec = e.do("POST", itemURL(id)+"/claim", friend, url.Values{"seen_price": {"8000"}})
	if !strings.HasPrefix(flash(rec), "It's yours") || e.item(id).Status != "claimed" {
		t.Fatalf("claim at the seen price: %q, status %s", flash(rec), e.item(id).Status)
	}

	// Same for entering a lottery or requesting.
	res = e.exec(`INSERT INTO items(title, mode, status, price_cents, created_at) VALUES('Desk','pick','open',4500,1)`)
	desk, _ := res.LastInsertId()
	rec = e.do("POST", itemURL(desk)+"/enter", friend, url.Values{"note": {"me"}, "seen_price": {"3000"}})
	var n int
	e.a.db.QueryRow(`SELECT COUNT(*) FROM requests WHERE item_id=?`, desk).Scan(&n)
	if !strings.Contains(flash(rec), "price changed to $45") || n != 0 {
		t.Fatalf("stale request: %q, %d requests", flash(rec), n)
	}

	// A page from before prices existed (no seen_price) saw everything as
	// free, so it can't claim or enter a priced item unseen; a garbled value
	// is refused too.
	res = e.exec(`INSERT INTO items(title, mode, status, price_cents, created_at) VALUES('Lamp','fcfs','open',1500,1)`)
	lamp, _ := res.LastInsertId()
	for _, form := range []url.Values{{}, {"seen_price": {"abc"}}, {"seen_price": {"-1500"}}} {
		rec = e.do("POST", itemURL(lamp)+"/claim", friend, form)
		if e.item(lamp).Status != "open" || strings.HasPrefix(flash(rec), "It's yours") {
			t.Fatalf("claim with %v went through: %q", form, flash(rec))
		}
		rec = e.do("POST", itemURL(desk)+"/enter", friend, url.Values{"note": {"me"}, "seen_price": form["seen_price"]})
		e.a.db.QueryRow(`SELECT COUNT(*) FROM requests WHERE item_id=?`, desk).Scan(&n)
		if n != 0 {
			t.Fatalf("enter with %v went through: %q", form, flash(rec))
		}
	}

	// A rejected entry never reveals a hidden item's price.
	res = e.exec(`INSERT INTO items(title, mode, status, price_cents, created_at) VALUES('Rug','pick','hidden',9900,1)`)
	rug, _ := res.LastInsertId()
	rec = e.do("POST", itemURL(rug)+"/enter", friend, url.Values{"note": {"me"}, "seen_price": {"0"}})
	if strings.Contains(flash(rec), "$99") {
		t.Fatalf("hidden price leaked: %q", flash(rec))
	}

	// The item page's forms carry the price.
	if page := e.do("GET", itemURL(desk), friend, nil).Body.String(); !strings.Contains(page, `name="seen_price" value="4500"`) {
		t.Error("request form doesn't carry the price")
	}
}
