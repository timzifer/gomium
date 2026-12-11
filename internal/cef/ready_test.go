package cef

import (
	"strings"
	"testing"
	"time"
)

func TestReadinessLoadSequence(t *testing.T) {
	var r readiness
	now := time.Now()
	opts := ReadyOptions{}

	if w, _, _, _ := r.check(opts, now); w != "" {
		t.Fatalf("fresh browser without navigation: waiting %q", w)
	}

	r.navigationRequested()
	if w, _, _, _ := r.check(opts, now); w != "load" {
		t.Fatalf("after LoadUrl: waiting %q, want load", w)
	}
	// an earlier load finishing before ours started must not count
	r.loadingStateChanged(false)
	if w, _, _, _ := r.check(opts, now); w != "load" {
		t.Fatalf("stale loading=false: waiting %q, want load", w)
	}

	r.loadingStateChanged(true)
	r.mainFrameCommitted()
	if w, _, _, _ := r.check(opts, now); w != "load" {
		t.Fatalf("while loading: waiting %q, want load", w)
	}
	r.mainFrameLoaded(404)
	r.loadingStateChanged(false)
	w, _, loadErr, status := r.check(opts, now)
	if w != "" || loadErr != nil || status != 404 {
		t.Fatalf("loaded: waiting %q, err %v, status %d", w, loadErr, status)
	}
}

func TestReadinessLoadError(t *testing.T) {
	var r readiness
	r.navigationRequested()
	r.loadingStateChanged(true)
	r.mainFrameFailed(-105, "ERR_NAME_NOT_RESOLVED", "https://nope.invalid/")
	// the error page commits afterwards
	r.mainFrameCommitted()
	r.loadingStateChanged(false)
	_, _, loadErr, _ := r.check(ReadyOptions{}, time.Now())
	if loadErr == nil || loadErr.Code != -105 {
		t.Fatalf("want load error -105, got %v", loadErr)
	}

	// a new navigation forgets it
	r.navigationRequested()
	if _, _, loadErr, _ := r.check(ReadyOptions{}, time.Now()); loadErr != nil {
		t.Fatalf("error survived a new navigation: %v", loadErr)
	}
}

func TestReadinessAbortIsNoError(t *testing.T) {
	var r readiness
	r.navigationRequested()
	r.loadingStateChanged(true)
	r.mainFrameFailed(errAborted, "ERR_ABORTED", "https://a/")
	if w, _, loadErr, _ := r.check(ReadyOptions{}, time.Now()); loadErr != nil || w != "load" {
		t.Fatalf("aborted navigation: waiting %q, err %v", w, loadErr)
	}
}

func TestReadinessNetworkIdle(t *testing.T) {
	var r readiness
	opts := ReadyOptions{NetworkIdle: 500 * time.Millisecond}

	r.requestStarted(1)
	r.requestStarted(2)
	now := time.Now()
	if w, _, _, _ := r.check(opts, now); !strings.HasPrefix(w, "network (2") {
		t.Fatalf("two open: waiting %q", w)
	}
	allowTwo := opts
	allowTwo.NetworkIdleMaxInflight = 2
	if w, retry, _, _ := r.check(allowTwo, now); !strings.HasPrefix(w, "network") || retry <= 0 {
		t.Fatalf("two open, two allowed, not quiet yet: waiting %q retry %v", w, retry)
	}
	if w, _, _, _ := r.check(allowTwo, now.Add(time.Second)); w != "" {
		t.Fatalf("two open, two allowed, quiet: waiting %q", w)
	}

	r.requestFinished(1)
	r.requestFinished(2)
	r.requestFinished(3) // unknown id: no change
	now = time.Now()
	if _, retry, _, _ := r.check(opts, now); retry <= 0 {
		t.Fatal("just went idle: want a retry delay")
	}
	if w, _, _, _ := r.check(opts, now.Add(time.Second)); w != "" {
		t.Fatalf("idle: waiting %q", w)
	}
}

func TestReadinessCommitDropsStaleRequests(t *testing.T) {
	var r readiness
	r.requestStarted(7)
	r.mainFrameCommitted()
	opts := ReadyOptions{NetworkIdle: time.Millisecond}
	if w, _, _, _ := r.check(opts, time.Now().Add(time.Second)); w != "" {
		t.Fatalf("stale request still counted: waiting %q", w)
	}
}

func TestReadinessWakesWaiters(t *testing.T) {
	var r readiness
	ch := r.waitChan()
	r.requestStarted(1)
	select {
	case <-ch:
	default:
		t.Fatal("waiter not woken")
	}
}

func TestPageCheckScript(t *testing.T) {
	if (ReadyOptions{}).needsPageCheck() {
		t.Fatal("zero options need no page check")
	}
	script := ReadyOptions{Fonts: true, Images: true, Expression: "window.done // set by the app"}.pageCheckScript()
	for _, want := range []string{"'fonts'", "'images'", "loading = 'eager'", "window.done // set by the app\n)"} {
		if !strings.Contains(script, want) {
			t.Errorf("script lacks %q:\n%s", want, script)
		}
	}
	if strings.Contains(ReadyOptions{Expression: "x"}.pageCheckScript(), "'fonts'") {
		t.Error("fonts check without Fonts")
	}
}
