package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"mangahub/internal/model/protocol"
)

// Concurrent releases of one manga: the count never goes down, the final
// total is the highest accepted one, and only accepted releases are announced.
func TestReviewConcurrentReleasesNeverDecrease(t *testing.T) {
	catalogAddr, _ := startSeededCatalog(t)
	base, udpAddr := startReleaseBackend(t, catalogAddr)
	register(t, base, "admin", "secret123")
	tok := login(t, base, "admin", "secret123")
	sub := subscribeUDP(t, udpAddr, tok)

	const n = 20 // chapters 1101..1120 against a current total of 1100
	codes := make([]int, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i], _ = postRelease(t, base, tok, testAdminToken, "one-piece", fmt.Sprintf(`{"chapter":%d}`, 1101+i))
		}(i)
	}
	wg.Wait()

	accepted := map[int]bool{}
	for i, code := range codes {
		switch code {
		case http.StatusOK:
			accepted[1101+i] = true
		case http.StatusBadRequest: // lost the race to a higher count
		default:
			t.Errorf("release %d: HTTP %d, want 200 or 400", 1101+i, code)
		}
	}
	if !accepted[1120] {
		t.Errorf("the highest release 1120 was rejected; accepted=%v", accepted)
	}
	if code, body := do(t, "GET", base+"/api/manga/one-piece", "", ""); code != http.StatusOK || body["total_chapters"] != float64(1120) {
		t.Fatalf("final catalog total: %d %v, want 1120", code, body)
	}

	got := map[int]bool{}
	for {
		d := readDatagram(t, sub, 500*time.Millisecond)
		if d == "" {
			break
		}
		var ev protocol.NewChapter
		if err := json.Unmarshal([]byte(d), &ev); err != nil || ev.Type != protocol.TypeNewChapter {
			t.Fatalf("unexpected datagram %q", d)
		}
		if !accepted[ev.Chapter] || got[ev.Chapter] {
			t.Errorf("alert for chapter %d: accepted=%v, duplicate=%v", ev.Chapter, accepted[ev.Chapter], got[ev.Chapter])
		}
		got[ev.Chapter] = true
	}
	// Loopback normally loses nothing; fewer alerts would be best-effort loss, more would be a bug.
	if len(got) != len(accepted) {
		t.Logf("received %d of %d alerts (UDP best-effort)", len(got), len(accepted))
	}
}

// Boundaries of the chapter field that TestReleaseInvalidInput does not hit.
func TestReviewReleaseChapterBoundaries(t *testing.T) {
	catalogAddr, _ := startSeededCatalog(t)
	base, udpAddr := startReleaseBackend(t, catalogAddr)
	register(t, base, "admin", "secret123")
	tok := login(t, base, "admin", "secret123")
	sub := subscribeUDP(t, udpAddr, tok)

	for name, body := range map[string]string{
		"MaxInt32+1": `{"chapter":2147483648}`,
		"fraction":   `{"chapter":1101.5}`,
		"null":       `{"chapter":null}`,
		"zero":       `{"chapter":0}`,
		"empty body": ``,
	} {
		if code, out := postRelease(t, base, tok, testAdminToken, "one-piece", body); code != http.StatusBadRequest || out["error"] == "" {
			t.Errorf("%s: got %d %v, want 400 with JSON error", name, code, out)
		}
	}
	if got := readDatagram(t, sub, 300*time.Millisecond); got != "" {
		t.Fatalf("rejected release still sent %s", got)
	}

	// MaxInt32 itself is a valid, if silly, count: it must not overflow on the way to gRPC.
	code, out := postRelease(t, base, tok, testAdminToken, "one-piece", `{"chapter":2147483647}`)
	if m, _ := out["manga"].(map[string]any); code != http.StatusOK || m["total_chapters"] != float64(2147483647) {
		t.Fatalf("MaxInt32: got %d %v, want 200 with total_chapters 2147483647", code, out)
	}
	if got := readDatagram(t, sub, 2*time.Second); got == "" {
		t.Fatal("accepted release sent no alert")
	}
}
