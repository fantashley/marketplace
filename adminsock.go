package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"time"
)

// The admin socket lets a local tool (e.g. a coding agent on the same host)
// draft items without the emailed sign-in link. It is a separate listener on
// a Unix socket with its own small mux: the kernel reports each connection's
// peer UID (SO_PEERCRED), and only UIDs in ADMIN_SOCKET_UIDS get through.
// Items created over it are always hidden and edits never change an item's
// status, so publishing stays a human action in the web UI. The TCP listener,
// cookies and sign-in are untouched.

type peerUIDKey struct{}

// socketPeer returns the verified peer UID of a request that arrived on the
// admin socket. ok is false for every TCP request.
func socketPeer(r *http.Request) (uid uint32, ok bool) {
	uid, ok = r.Context().Value(peerUIDKey{}).(uint32)
	return uid, ok
}

func (a *App) adminSocketRoutes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /admin/items", a.apiListItems)
	mux.HandleFunc("GET /admin/items/{id}", a.apiGetItem)
	mux.HandleFunc("POST /admin/items", a.createItem)
	mux.HandleFunc("POST /admin/items/{id}", a.updateItem)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { // keep every answer JSON
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Not found. See the README for the admin socket's endpoints."})
	})
	return securityHeaders(a.requirePeerAdmin(mux))
}

// requirePeerAdmin fails closed: no peer UID (lookup failed) or one that
// isn't allowed gets a 403, never a fallback to cookies.
func (a *App) requirePeerAdmin(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uid, ok := socketPeer(r)
		if !ok || !a.cfg.AdminSocketUIDs[uid] {
			// %q: the path is caller-controlled and percent-decoded, so it
			// could otherwise forge log lines.
			if ok {
				log.Printf("admin socket: refused uid %d (%s %q)", uid, r.Method, r.URL.Path)
			} else {
				log.Printf("admin socket: refused connection with unknown peer (%s %q)", r.Method, r.URL.Path)
			}
			// Don't read (or wait for) whatever body they send: hang up
			// after the 403.
			http.NewResponseController(w).SetReadDeadline(time.Now())
			w.Header().Set("Connection", "close")
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "This user isn't allowed to use the admin socket."})
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Use GET or POST."})
			return
		}
		h.ServeHTTP(w, r)
	})
}

// Admin socket deadlines. The socket is world-connectable (the UID check is
// the gate), so no client gets to hold a connection open indefinitely. The
// read deadline covers the whole request, photos included; over a local
// socket even the 200 MB upload limit takes seconds.
const (
	adminReadTimeout  = 2 * time.Minute
	adminWriteTimeout = 2 * time.Minute
)

func (a *App) newAdminServer() *http.Server {
	return &http.Server{
		Handler: a.adminSocketRoutes(),
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			uid, err := a.peerUID(c)
			if err != nil {
				log.Printf("admin socket: reading peer credentials: %v", err)
				return ctx
			}
			return context.WithValue(ctx, peerUIDKey{}, uid)
		},
		// Otherwise net/http answers "OPTIONS *" itself, before
		// requirePeerAdmin sees the request.
		DisableGeneralOptionsHandler: true,
		ReadHeaderTimeout:            10 * time.Second,
		ReadTimeout:                  adminReadTimeout,
		WriteTimeout:                 adminWriteTimeout,
		IdleTimeout:                  time.Minute,
	}
}

// listenAdminSocket binds the admin socket at path. It first takes an
// exclusive lock on path+".lock", held until the listener closes, so only
// one process owns the path. Under that lock any socket file already there
// is a leftover from a crashed run and is replaced; anything else at the
// path is left alone and reported.
func listenAdminSocket(path string) (net.Listener, error) {
	unlock, err := lockPath(path + ".lock")
	if err != nil {
		return nil, err
	}
	ln, err := bindAdminSocket(path)
	if err != nil {
		unlock()
		return nil, err
	}
	return &lockedListener{Listener: ln, unlock: unlock}, nil
}

// lockedListener releases the path lock after the listener (and with it
// the socket file) is gone.
type lockedListener struct {
	net.Listener
	unlock func()
}

func (l *lockedListener) Close() error {
	err := l.Listener.Close()
	l.unlock()
	return err
}

func bindAdminSocket(path string) (net.Listener, error) {
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode().Type() != fs.ModeSocket {
			return nil, fmt.Errorf("%s exists and isn't a socket; not touching it", path)
		}
		// We hold the lock, so no marketplace instance owns this socket.
		// Still don't take it from some other program listening on it.
		c, err := net.DialTimeout("unix", path, 200*time.Millisecond)
		switch {
		case err == nil:
			c.Close()
			return nil, fmt.Errorf("%s is in use by another process", path)
		case errors.Is(err, syscall.ECONNREFUSED):
			if err := os.Remove(path); err != nil {
				return nil, fmt.Errorf("removing stale socket: %w", err)
			}
		default:
			return nil, fmt.Errorf("checking existing socket %s: %w", path, err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	// The service's UMask makes the socket owner-only; open it up so the
	// allowed UIDs can connect. requirePeerAdmin decides who gets in.
	if err := os.Chmod(path, 0o666); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// ---- JSON ----

// wantsJSON: socket callers always get JSON (there's no web page to send
// them back to); web clients get it when they ask for it.
func wantsJSON(r *http.Request) bool {
	if _, ok := socketPeer(r); ok {
		return true
	}
	return strings.Contains(r.Header.Get("Accept"), "application/json")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

type photoJSON struct {
	ID  int64  `json:"id"`
	URL string `json:"url"`
}

type itemJSON struct {
	ID            int64      `json:"id"`
	URL           string     `json:"url"`
	Title         string     `json:"title,omitempty"`
	Description   string     `json:"description"`
	Mode          string     `json:"mode,omitempty"`
	Status        string     `json:"status,omitempty"`
	LotteryEndsAt *time.Time `json:"lottery_ends_at"`
	// Read-only, and deliberately not named like the lottery_hours input:
	// sending a length back would restart the lottery from now.
	LotteryWindowHours float64 `json:"lottery_window_hours,omitempty"`
	Handoff            string  `json:"handoff"`
	HandoffNote        string  `json:"handoff_note"`
	AvailableFrom      string  `json:"available_from"`
	// Price is "Free" or like "$80"; it can be sent back as the "price"
	// field unchanged. PriceCents is the same as a number.
	Price      string `json:"price"`
	PriceCents int64  `json:"price_cents"`
	// Category and Tags, each with its source: "ai" (picked automatically,
	// or "" while not done yet) or "manual" (set by an admin). Send
	// category/tags only to set them by hand; leave them out to keep them
	// automatic.
	Category       string      `json:"category"`
	CategorySource string      `json:"category_source"`
	Tags           []string    `json:"tags"`
	TagsSource     string      `json:"tags_source"`
	CreatedAt      time.Time   `json:"created_at"`
	Photos         []photoJSON `json:"photos"`
	Warning        string      `json:"warning,omitempty"`
}

func (a *App) toJSON(it *Item) itemJSON {
	j := itemJSON{
		ID: it.ID, URL: a.cfg.BaseURL + itemURL(it.ID), Title: it.Title, Description: it.Description,
		Mode: it.Mode, Status: it.Status, Handoff: it.Handoff, HandoffNote: it.HandoffNote,
		AvailableFrom: it.AvailableFrom, CreatedAt: it.CreatedAt, Photos: []photoJSON{},
		Price: it.Price(), PriceCents: it.PriceCents,
		Category: it.Category, CategorySource: source(it.CategoryManual, it.Category != ""),
		Tags: append([]string{}, it.Tags...), TagsSource: source(it.TagsManual, len(it.Tags) > 0),
	}
	if !it.LotteryEndsAt.IsZero() {
		t := it.LotteryEndsAt
		j.LotteryEndsAt = &t
	}
	if it.LotterySecs > 0 {
		j.LotteryWindowHours = float64(it.LotterySecs) / 3600
	}
	for _, p := range it.Photos {
		j.Photos = append(j.Photos, photoJSON{ID: p.ID, URL: a.cfg.BaseURL + "/photos/" + p.Filename})
	}
	return j
}

// The read endpoints don't settle lotteries (the web pages do): reading
// shouldn't draw a winner and send emails. The background loop catches up.

func (a *App) apiListItems(w http.ResponseWriter, r *http.Request) {
	items, err := a.listItems(0, "")
	if err != nil {
		a.failServer(w, r, err)
		return
	}
	out := []itemJSON{}
	for _, it := range items {
		out = append(out, a.toJSON(it))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (a *App) apiGetItem(w http.ResponseWriter, r *http.Request) {
	it, err := a.getItem(0, pathID(r))
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "No such item."})
		return
	} else if err != nil {
		a.failServer(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, a.toJSON(it))
}

// respondSaved answers a successful create or update: the item as JSON for
// API clients, otherwise the usual flash and redirect to the item page.
func (a *App) respondSaved(w http.ResponseWriter, r *http.Request, id int64, status int, flashMsg, warning string) {
	if !wantsJSON(r) {
		if warning != "" {
			flashMsg = strings.TrimSuffix(flashMsg, ".") + ", but: " + warning
		}
		a.setFlash(w, flashMsg)
		http.Redirect(w, r, itemURL(id), http.StatusSeeOther)
		return
	}
	url := a.cfg.BaseURL + itemURL(id)
	if status == http.StatusCreated {
		w.Header().Set("Location", url)
	}
	it, err := a.getItem(0, id)
	if err != nil {
		// The write is committed: report success with the id, so the
		// client doesn't retry and create a duplicate. Only the fields we
		// know, so missing ones don't read as stored empty values.
		log.Printf("item %d saved, but reloading it failed: %v", id, err)
		writeJSON(w, status, map[string]any{"id": id, "url": url,
			"warning": strings.TrimSpace("Saved, but the saved item couldn't be loaded. " + warning)})
		return
	}
	j := a.toJSON(it)
	j.Warning = warning
	writeJSON(w, status, j)
}

// fail reports a problem with the request: JSON for API clients, otherwise a
// flash message and a redirect back to the form.
func (a *App) fail(w http.ResponseWriter, r *http.Request, status int, msg, back string) {
	if wantsJSON(r) {
		writeJSON(w, status, map[string]string{"error": msg})
		return
	}
	a.setFlash(w, msg)
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func (a *App) failServer(w http.ResponseWriter, r *http.Request, err error) {
	if wantsJSON(r) {
		log.Printf("error: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Something went wrong."})
		return
	}
	a.serverError(w, err)
}

// parseItemBody reads a create/update request: multipart (with photos) or,
// for text-only edits from scripts, a plain url-encoded form. It picks the
// parser from the Content-Type and calls it once: ParseMultipartForm on a
// url-encoded body would swallow a parse error and leave a partial form.
func parseItemBody(w http.ResponseWriter, r *http.Request) (status int, msg string) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload)
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	var err error
	switch mediaType {
	case "multipart/form-data":
		err = r.ParseMultipartForm(32 << 20)
	case "application/x-www-form-urlencoded":
		err = r.ParseForm()
	default:
		return http.StatusUnsupportedMediaType, "Send the item as multipart/form-data or application/x-www-form-urlencoded."
	}
	var tooBig *http.MaxBytesError
	switch {
	case err == nil:
		return 0, ""
	case errors.As(err, &tooBig):
		return http.StatusRequestEntityTooLarge, "Upload too large."
	default:
		return http.StatusBadRequest, "Upload failed (too large?)."
	}
}

func source(manual, set bool) string {
	switch {
	case manual:
		return "manual"
	case set:
		return "ai"
	}
	return ""
}
