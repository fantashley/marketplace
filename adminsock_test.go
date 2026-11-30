package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const agentUID = 1000

// socketEnv is a testEnv with the admin socket enabled for agentUID.
func socketEnv(t *testing.T) (*testEnv, http.Handler) {
	e := newTestEnv(t)
	e.a.cfg.AdminSocketUIDs = map[uint32]bool{agentUID: true}
	return e, e.a.adminSocketRoutes()
}

// sockReq builds a request as it would arrive on the admin socket from uid
// (nil = the peer lookup failed).
func sockReq(method, path string, uid *uint32, body io.Reader, contentType string) *http.Request {
	req := httptest.NewRequest(method, path, body)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Accept", "application/json")
	if uid != nil {
		req = req.WithContext(context.WithValue(req.Context(), peerUIDKey{}, *uid))
	}
	return req
}

func uidp(u uint32) *uint32 { return new(u) }

// multipartBody encodes fields plus optional files under "photos".
func multipartBody(t *testing.T, fields map[string]string, files map[string][]byte) (io.Reader, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		mw.WriteField(k, v)
	}
	for name, data := range files {
		fw, err := mw.CreateFormFile("photos", name)
		if err != nil {
			t.Fatal(err)
		}
		fw.Write(data)
	}
	mw.Close()
	return &buf, mw.FormDataContentType()
}

func serve(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decodeItem(t *testing.T, rec *httptest.ResponseRecorder) itemJSON {
	t.Helper()
	var j itemJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &j); err != nil {
		t.Fatalf("decoding %q: %v", rec.Body.String(), err)
	}
	return j
}

// A 1×1 PNG, enough for http.DetectContentType.
var tinyPNG = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89\x00\x00\x00\rIDATx\x9cc\xf8\x0f\x00\x00\x01\x01\x00\x05\x18\xd8N\x00\x00\x00\x00IEND\xaeB`\x82")

func TestSocketCreateIsAlwaysHidden(t *testing.T) {
	e, h := socketEnv(t)
	body, ct := multipartBody(t, map[string]string{
		"title": "Braun IPL", "description": "Like new", "mode": "lottery", "lottery_hours": "24",
		"handoff": "flexible", "status": "open",
	}, map[string][]byte{"ipl.png": tinyPNG})
	rec := serve(h, sockReq("POST", "/admin/items", uidp(agentUID), body, ct))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	j := decodeItem(t, rec)
	if j.Status != "hidden" || j.Title != "Braun IPL" || len(j.Photos) != 1 || j.Warning != "" {
		t.Fatalf("got %+v", j)
	}
	if loc := rec.Header().Get("Location"); loc != "http://test/items/"+itoa(j.ID) {
		t.Fatalf("Location %q", loc)
	}
	if it := e.item(j.ID); it.Status != "hidden" {
		t.Fatalf("stored status %q", it.Status)
	}
	var published any
	e.a.db.QueryRow(`SELECT published_at FROM items WHERE id=?`, j.ID).Scan(&published)
	if published != nil {
		t.Fatalf("draft has published_at %v, so it would be announced", published)
	}
}

func TestSocketEditNeverChangesStatus(t *testing.T) {
	e, h := socketEnv(t)
	draft := e.exec(`INSERT INTO items(title, mode, status, created_at) VALUES('Lamp','fcfs','hidden',?)`, time.Now().Unix())
	draftID, _ := draft.LastInsertId()
	open := e.exec(`INSERT INTO items(title, mode, status, published_at, notified, created_at) VALUES('Rug','fcfs','open',?,1,?)`, time.Now().Unix(), time.Now().Unix())
	openID, _ := open.LastInsertId()

	// Plain url-encoded edits work, and asking to publish is ignored.
	form := url.Values{"title": {"Desk lamp"}, "mode": {"fcfs"}, "status": {"open"}}
	rec := serve(h, sockReq("POST", "/admin/items/"+itoa(draftID), uidp(agentUID), strings.NewReader(form.Encode()), "application/x-www-form-urlencoded"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if j := decodeItem(t, rec); j.Status != "hidden" || j.Title != "Desk lamp" {
		t.Fatalf("got %+v", j)
	}

	// Leaving status out (which the web form reads as "open") or asking to
	// hide doesn't change a published item either.
	form = url.Values{"title": {"Wool rug"}, "mode": {"fcfs"}, "status": {"hidden"}}
	rec = serve(h, sockReq("POST", "/admin/items/"+itoa(openID), uidp(agentUID), strings.NewReader(form.Encode()), "application/x-www-form-urlencoded"))
	if j := decodeItem(t, rec); rec.Code != http.StatusOK || j.Status != "open" || j.Title != "Wool rug" {
		t.Fatalf("status %d, got %+v", rec.Code, j)
	}
}

func TestSocketRefusesOtherCallers(t *testing.T) {
	e, h := socketEnv(t)
	_, adminCookie := e.user(adminEmail, "Admin")
	body, ct := multipartBody(t, map[string]string{"title": "X", "mode": "fcfs"}, nil)
	for name, uid := range map[string]*uint32{"other uid": uidp(agentUID + 1), "unknown peer": nil} {
		req := sockReq("POST", "/admin/items", uid, body, ct)
		req.AddCookie(adminCookie) // a valid admin session doesn't help
		if rec := serve(h, req); rec.Code != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", name, rec.Code)
		}
	}
	var n int
	e.a.db.QueryRow(`SELECT COUNT(*) FROM items`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d items created", n)
	}
}

func TestSocketOnlyServesItemRoutes(t *testing.T) {
	e, h := socketEnv(t)
	res := e.exec(`INSERT INTO items(title, mode, status, created_at) VALUES('Lamp','fcfs','open',?)`, time.Now().Unix())
	id, _ := res.LastInsertId()
	for _, path := range []string{
		"/admin/items/" + itoa(id) + "/delete", "/admin/people", "/items/" + itoa(id) + "/claim",
		"/profile", "/login", "/admin/items/" + itoa(id) + "/award",
	} {
		rec := serve(h, sockReq("POST", path, uidp(agentUID), nil, ""))
		if rec.Code != http.StatusNotFound || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
			t.Errorf("POST %s: status %d (%s), want a JSON 404", path, rec.Code, rec.Header().Get("Content-Type"))
		}
	}
	if it := e.item(id); it.Status != "open" {
		t.Fatalf("item changed: %+v", it)
	}
}

func TestSocketReadsItems(t *testing.T) {
	e, h := socketEnv(t)
	res := e.exec(`INSERT INTO items(title, description, mode, status, handoff, created_at) VALUES('Lamp','Brass','pick','hidden','pickup',?)`, time.Now().Unix())
	id, _ := res.LastInsertId()
	e.exec(`INSERT INTO photos(item_id, filename, position) VALUES(?, 'abc.jpg', 1)`, id)

	rec := serve(h, sockReq("GET", "/admin/items/"+itoa(id), uidp(agentUID), nil, ""))
	j := decodeItem(t, rec)
	if rec.Code != http.StatusOK || j.Title != "Lamp" || j.Description != "Brass" || j.Mode != "pick" ||
		j.Handoff != "pickup" || len(j.Photos) != 1 || j.Photos[0].URL != "http://test/photos/abc.jpg" {
		t.Fatalf("status %d, got %+v", rec.Code, j)
	}

	rec = serve(h, sockReq("GET", "/admin/items", uidp(agentUID), nil, ""))
	var list struct{ Items []itemJSON }
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Items) != 1 || list.Items[0].ID != id {
		t.Fatalf("list %s (%v)", rec.Body, err)
	}

	if rec := serve(h, sockReq("GET", "/admin/items/999", uidp(agentUID), nil, "")); rec.Code != http.StatusNotFound {
		t.Fatalf("missing item: status %d", rec.Code)
	}
}

func TestSocketErrorsAreJSON(t *testing.T) {
	e, h := socketEnv(t)
	body, ct := multipartBody(t, map[string]string{"mode": "fcfs"}, nil) // no title
	rec := serve(h, sockReq("POST", "/admin/items", uidp(agentUID), body, ct))
	var msg struct{ Error string }
	if rec.Code != http.StatusBadRequest || json.Unmarshal(rec.Body.Bytes(), &msg) != nil || msg.Error != "Title is required." {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}

	form := url.Values{"title": {"X"}, "mode": {"fcfs"}}
	rec = serve(h, sockReq("POST", "/admin/items/999", uidp(agentUID), strings.NewReader(form.Encode()), "application/x-www-form-urlencoded"))
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "error") {
		t.Fatalf("missing item: status %d: %s", rec.Code, rec.Body)
	}
	_ = e
}

func TestSocketReportsSkippedPhotos(t *testing.T) {
	e, h := socketEnv(t)
	body, ct := multipartBody(t, map[string]string{"title": "Lamp", "mode": "fcfs"},
		map[string][]byte{"notes.txt": []byte("not an image")})
	rec := serve(h, sockReq("POST", "/admin/items", uidp(agentUID), body, ct))
	j := decodeItem(t, rec)
	// The item was saved, so this is a 201 with a warning, not an error that
	// would invite a retry and a duplicate.
	if rec.Code != http.StatusCreated || !strings.Contains(j.Warning, "notes.txt") || len(j.Photos) != 0 {
		t.Fatalf("status %d, got %+v", rec.Code, j)
	}
	if it := e.item(j.ID); it.Title != "Lamp" {
		t.Fatalf("item not saved: %+v", it)
	}
}

func TestWebFormStillRedirects(t *testing.T) {
	e := newTestEnv(t)
	// Signed out: the admin form endpoint still sends you to sign in.
	rec := e.do("POST", "/admin/items", nil, url.Values{"title": {"X"}, "mode": {"fcfs"}})
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
		t.Fatalf("status %d, Location %q", rec.Code, rec.Header().Get("Location"))
	}
	// The JSON item routes exist only on the socket.
	_, c := e.user(adminEmail, "Admin")
	if rec := e.do("GET", "/admin/items", c, nil); rec.Code != http.StatusMethodNotAllowed && rec.Code != http.StatusNotFound {
		t.Fatalf("GET /admin/items over TCP: status %d", rec.Code)
	}
	// An admin's web post still publishes and redirects with a flash.
	rec = e.doMultipart("/admin/items", c, map[string]string{"title": "Chair", "mode": "fcfs"})
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(flash(rec), "Posted!") {
		t.Fatalf("status %d, flash %q", rec.Code, flash(rec))
	}
	if it := e.item(1); it.Status != "open" {
		t.Fatalf("status %q", it.Status)
	}
}

// shortTempDir avoids the ~104-byte limit on Unix socket paths, which
// t.TempDir() can exceed (especially inside the Nix build sandbox).
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "mkt-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// startSocket serves the admin socket for real and returns a client for it.
func startSocket(t *testing.T, a *App) (*http.Client, string) {
	t.Helper()
	path := filepath.Join(shortTempDir(t), "admin.sock")
	ln, err := listenAdminSocket(path)
	if err != nil {
		t.Fatal(err)
	}
	srv := a.newAdminServer()
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	client := &http.Client{Transport: &http.Transport{
		// A fresh connection per request, so each one gets its own peer
		// lookup (the UID is read once per connection).
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		},
	}}
	t.Cleanup(client.CloseIdleConnections)
	return client, path
}

func TestSocketServerPlumbsPeerUID(t *testing.T) {
	e, _ := socketEnv(t)
	var lookupFails atomic.Bool
	e.a.peerUID = func(net.Conn) (uint32, error) {
		if lookupFails.Load() {
			return agentUID, errors.New("no creds")
		}
		return agentUID, nil
	}
	client, path := startSocket(t, e.a)

	resp, err := client.Get("http://socket/admin/items")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("allowed peer: status %d", resp.StatusCode)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o666 {
		t.Fatalf("socket mode %v (%v)", fi.Mode(), err)
	}

	// A failed lookup must not fall through to "allowed".
	lookupFails.Store(true)
	resp, err = client.Get("http://socket/admin/items")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("failed lookup: status %d", resp.StatusCode)
	}
}

func TestListenAdminSocketPaths(t *testing.T) {
	dir := shortTempDir(t)

	// A regular file is never removed.
	file := filepath.Join(dir, "file.sock")
	os.WriteFile(file, []byte("keep"), 0o600)
	if _, err := listenAdminSocket(file); err == nil {
		t.Fatal("bound over a regular file")
	}
	if b, _ := os.ReadFile(file); string(b) != "keep" {
		t.Fatal("regular file was touched")
	}

	// A second instance can't take over (or later delete) the first's socket.
	owned := filepath.Join(dir, "owned.sock")
	first, err := listenAdminSocket(owned)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := listenAdminSocket(owned); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("second instance: %v", err)
	}
	first.Close()
	again, err := listenAdminSocket(owned) // the lock is released on close
	if err != nil {
		t.Fatalf("after close: %v", err)
	}
	again.Close()

	// A socket some other program is listening on is in use.
	live := filepath.Join(dir, "live.sock")
	ln, err := net.Listen("unix", live)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if _, err := listenAdminSocket(live); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("live socket: %v", err)
	}

	// A socket file left behind by a dead process is replaced.
	stale := filepath.Join(dir, "stale.sock")
	old, err := net.Listen("unix", stale)
	if err != nil {
		t.Fatal(err)
	}
	old.(*net.UnixListener).SetUnlinkOnClose(false)
	old.Close()
	ln2, err := listenAdminSocket(stale)
	if err != nil {
		t.Fatalf("stale socket: %v", err)
	}
	ln2.Close()
	if _, err := os.Lstat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket file left after close: %v", err)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestSocketRejectsBadBodies(t *testing.T) {
	e, h := socketEnv(t)
	res := e.exec(`INSERT INTO items(title, description, mode, status, created_at) VALUES('Lamp','Brass','fcfs','hidden',?)`, time.Now().Unix())
	id := itoa(must(res.LastInsertId()))

	// A malformed url-encoded body is an error, not a partial edit.
	rec := serve(h, sockReq("POST", "/admin/items/"+id, uidp(agentUID), strings.NewReader("title=New&mode=fcfs&description=%zz"), "application/x-www-form-urlencoded"))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed body: status %d: %s", rec.Code, rec.Body)
	}
	// Fields in the query string don't make up for an unsupported body.
	rec = serve(h, sockReq("POST", "/admin/items/"+id+"?title=New&mode=fcfs", uidp(agentUID), strings.NewReader("{}"), "application/json"))
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("json body: status %d: %s", rec.Code, rec.Body)
	}
	if it := e.item(must(res.LastInsertId())); it.Title != "Lamp" || it.Description != "Brass" {
		t.Fatalf("item changed: %+v", it)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestSocketAnswersJSONWithoutAccept(t *testing.T) {
	_, h := socketEnv(t)
	body, ct := multipartBody(t, map[string]string{"title": "Lamp", "mode": "fcfs"}, nil)
	req := sockReq("POST", "/admin/items", uidp(agentUID), body, ct)
	req.Header.Del("Accept")
	rec := serve(h, req)
	if rec.Code != http.StatusCreated || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("status %d, type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if flash(rec) != "" {
		t.Fatal("socket response set a flash cookie")
	}
}

func TestSocketReadsHaveNoSideEffects(t *testing.T) {
	e, h := socketEnv(t)
	friend, _ := e.user("friend@example.com", "Friend")
	past := time.Now().Add(-time.Hour).Unix()
	res := e.exec(`INSERT INTO items(title, mode, lottery_ends_at, lottery_secs, status, published_at, notified, created_at)
		VALUES('Couch','lottery',?,3600,'open',?,1,?)`, past, past, past)
	id := must(res.LastInsertId())
	e.exec(`INSERT INTO requests(item_id, user_id, note, created_at) VALUES(?,?,'',?)`, id, friend, past)

	serve(h, sockReq("GET", "/admin/items", uidp(agentUID), nil, ""))
	rec := serve(h, sockReq("GET", "/admin/items/"+itoa(id), uidp(agentUID), nil, ""))
	if it := e.item(id); it.Status != "open" {
		t.Fatalf("reading drew the lottery: status %q", it.Status)
	}
	// The window length is shown under a name the edit form doesn't read,
	// so sending the fields back can't restart the lottery.
	if strings.Contains(rec.Body.String(), `"lottery_hours"`) || !strings.Contains(rec.Body.String(), `"lottery_window_hours":1`) {
		t.Fatalf("body %s", rec.Body)
	}
}

func TestSocketMethodsAndOptions(t *testing.T) {
	e, _ := socketEnv(t)
	var allowed atomic.Bool
	e.a.peerUID = func(net.Conn) (uint32, error) {
		if allowed.Load() {
			return agentUID, nil
		}
		return agentUID + 1, nil
	}
	_, path := startSocket(t, e.a)

	// "OPTIONS *" goes through the UID check like everything else.
	if status := rawStatus(t, path, "OPTIONS * HTTP/1.1\r\nHost: x\r\n\r\n"); status != "403" {
		t.Fatalf("OPTIONS * from a refused uid: %s", status)
	}
	allowed.Store(true)
	if status := rawStatus(t, path, "HEAD /admin/items HTTP/1.1\r\nHost: x\r\n\r\n"); status != "405" {
		t.Fatalf("HEAD: %s", status)
	}
}

// A refused caller can't hold the connection open by trickling a body: the
// 403 comes straight back without waiting for it.
func TestSocketRefusalDoesNotWaitForBody(t *testing.T) {
	e, _ := socketEnv(t)
	e.a.peerUID = func(net.Conn) (uint32, error) { return agentUID + 1, nil }
	_, path := startSocket(t, e.a)
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(3 * time.Second))
	io.WriteString(c, "POST /admin/items HTTP/1.1\r\nHost: x\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: 100000\r\n\r\ntitle=")
	// The server must send the 403 and then hang up, rather than keep the
	// connection open waiting to drain the rest of the body.
	resp, err := io.ReadAll(c)
	if err != nil {
		t.Fatalf("connection still open after the refusal: %v (read %q)", err, resp)
	}
	if !strings.HasPrefix(string(resp), "HTTP/1.1 403") {
		t.Fatalf("response %q", resp)
	}
}

// rawStatus sends req over the socket as-is and returns the response's status
// code, failing if it doesn't arrive within a few seconds.
func rawStatus(t *testing.T, path, req string) string {
	t.Helper()
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(c, req); err != nil {
		t.Fatal(err)
	}
	line := make([]byte, 12) // "HTTP/1.1 403"
	if _, err := io.ReadFull(c, line); err != nil {
		t.Fatalf("reading response: %v", err)
	}
	return string(line[9:12])
}
