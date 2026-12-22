//go:build integration

package integration

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

// An operator-controlled witness sets X-BM-Exit by observed source address.
// Only opaque case numbers and outcomes are logged, never targets or exits.
func TestFieldHTTPS(t *testing.T) {
	if os.Getenv("BM_FIELD_CONSENT") != "1" {
		t.Skip("explicit field run only")
	}
	f, err := os.Open(os.Getenv("BM_FIELD_FILE"))
	if err != nil {
		t.Fatal("missing local field matrix")
	}
	defer f.Close()
	var cases []struct{ URL, Exit, SHA256 string }
	d := json.NewDecoder(io.LimitReader(f, 65536))
	d.DisallowUnknownFields()
	if d.Decode(&cases) != nil || len(cases) == 0 || len(cases) > 32 || d.Decode(new(any)) != io.EOF {
		t.Fatal("invalid matrix")
	}
	for i, c := range cases {
		u, e := url.Parse(c.URL)
		digest, bad := hex.DecodeString(c.SHA256)
		if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || bad != nil || len(digest) != sha256.Size || strings.TrimSpace(c.Exit) == "" {
			t.Fatalf("invalid case %d", i+1)
		}
	}
	tr := &http.Transport{DisableKeepAlives: true, DisableCompression: true}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for i, c := range cases {
		start := time.Now()
		resp, e := client.Get(c.URL)
		if e != nil {
			t.Errorf("case %d transport failed", i+1)
			continue
		}
		h := sha256.New()
		n, e := io.Copy(h, io.LimitReader(resp.Body, (4<<20)+1))
		resp.Body.Close()
		if e != nil || resp.StatusCode != 200 || n == 0 || n > 4<<20 || !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), c.SHA256) || resp.Header.Get("X-BM-Exit") != c.Exit {
			t.Errorf("case %d exit or content mismatch (HTTP %d)", i+1, resp.StatusCode)
			continue
		}
		t.Logf("case %d exit and content verified, %d bytes in %s", i+1, n, time.Since(start))
	}
}
