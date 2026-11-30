//go:build linux

package main

import (
	"net/http"
	"os"
	"testing"
)

// The real SO_PEERCRED lookup: this test process is the peer, so its own uid
// gets in and any other uid list keeps it out.
func TestSocketChecksRealPeerCredentials(t *testing.T) {
	me := uint32(os.Getuid())
	for _, tc := range []struct {
		name    string
		allowed uint32
		want    int
	}{
		{"own uid allowed", me, http.StatusCreated},
		{"only another uid allowed", me + 1, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestEnv(t)
			e.a.cfg.AdminSocketUIDs = map[uint32]bool{tc.allowed: true}
			client, _ := startSocket(t, e.a)
			body, ct := multipartBody(t, map[string]string{"title": "Lamp", "mode": "fcfs"}, nil)
			req, _ := http.NewRequest("POST", "http://socket/admin/items", body)
			req.Header.Set("Content-Type", ct)
			req.Header.Set("Accept", "application/json")
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Fatalf("status %d, want %d", resp.StatusCode, tc.want)
			}
		})
	}
}
