package main

import (
	"net/http/httptest"
	"testing"
	"time"
)

func getFleetPage(t *testing.T, f *webFleet, path string) {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	req.RemoteAddr = "127.0.0.1:5555"
	req.Host = "localhost"
	rec := httptest.NewRecorder()
	webHandler(f, webAllow{}, nil).ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("GET %s = %d", path, rec.Code)
	}
}

// With nobody looking at the page, a changed fleet costs no headline call.
func TestHeadlineWorkerIdleWithNobodyLooking(t *testing.T) {
	f := newWebFleet()
	f.publish(webTestSnapshot(), RateLimits{}, false, nil, time.Now())
	d := &fakeDoer{body: headlineResponse("Fixing the build.")}
	w := startHeadlineWorker(f, testSummarizer(d), 0)
	defer w.stop()
	w.poke()
	time.Sleep(50 * time.Millisecond)
	if n := d.calls.Load(); n != 0 {
		t.Errorf("%d headline calls with no viewer, want 0", n)
	}
}

// The first request after a quiet spell, page or API, brings a headline
// without waiting for the next publish; after headlineViewWindow without one,
// pokes go quiet again.
func TestHeadlineWorkerWakesOnTheFirstViewAfterQuiet(t *testing.T) {
	for _, path := range []string{"/", "/api/fleet"} {
		t.Run(path, func(t *testing.T) {
			f := newWebFleet()
			f.publish(webTestSnapshot(), RateLimits{}, false, nil, time.Now())
			d := &fakeDoer{body: headlineResponse("Fixing the build.")}
			w := startHeadlineWorker(f, testSummarizer(d), 0)
			defer w.stop()
			getFleetPage(t, f, path)
			waitForHeadline(t, f, "Fixing the build.")

			// The viewer left headlineViewWindow ago.
			f.mu.Lock()
			f.viewedAt = time.Now().Add(-headlineViewWindow - time.Second)
			f.mu.Unlock()
			snap := webTestSnapshot()
			snap.Sessions[0].Summary = "opening the PR"
			f.publish(snap, RateLimits{}, false, nil, time.Now())
			w.poke()
			time.Sleep(50 * time.Millisecond)
			if n := d.calls.Load(); n != 1 {
				t.Errorf("%d calls after the viewer left, want 1", n)
			}
		})
	}
	if headlineViewWindow < time.Minute || headlineViewWindow > 10*time.Minute {
		t.Errorf("headlineViewWindow = %v, want a few minutes", headlineViewWindow)
	}
}
