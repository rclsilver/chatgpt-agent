package events

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// sseClient is one open /events stream.
type sseClient struct {
	resp   *http.Response
	r      *bufio.Reader
	cancel context.CancelFunc
}

func connect(t *testing.T, url string) *sseClient {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	c := &sseClient{resp: resp, r: bufio.NewReader(resp.Body), cancel: cancel}
	t.Cleanup(c.close)
	return c
}

func (c *sseClient) close() {
	c.cancel()
	c.resp.Body.Close()
}

// next returns the next SSE block (lines up to a blank line), without the
// trailing blank line. It fails the test after 5 s.
func (c *sseClient) next(t *testing.T) string {
	t.Helper()
	type result struct {
		block string
		err   error
	}
	done := make(chan result, 1)
	go func() {
		var b strings.Builder
		for {
			line, err := c.r.ReadString('\n')
			if err != nil {
				done <- result{b.String(), err}
				return
			}
			if line == "\n" {
				done <- result{b.String(), nil}
				return
			}
			b.WriteString(line)
		}
	}()
	select {
	case res := <-done:
		if res.err != nil {
			t.Fatalf("read: %v (got %q)", res.err, res.block)
		}
		return res.block
	case <-time.After(5 * time.Second):
		t.Fatal("no event within 5 s")
		return ""
	}
}

// waitFor polls cond for up to 5 s.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestHubDeliversToSubscriber(t *testing.T) {
	h := NewHub()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close) // after the clients (cleanups run last-in first-out)

	a, b := connect(t, srv.URL), connect(t, srv.URL)
	for _, c := range []*sseClient{a, b} {
		if ct := c.resp.Header.Get("Content-Type"); ct != "text/event-stream" {
			t.Errorf("Content-Type = %q", ct)
		}
		if v := c.resp.Header.Get("X-Accel-Buffering"); v != "no" {
			t.Errorf("X-Accel-Buffering = %q", v)
		}
		if v := c.resp.Header.Get("Cache-Control"); v != "no-cache" {
			t.Errorf("Cache-Control = %q", v)
		}
	}
	if n := h.subscribers(); n != 2 {
		t.Fatalf("subscribers = %d, want 2", n)
	}

	h.Publish("cart", map[string]int{"max": 10})
	want := "event: cart\ndata: {\"max\":10}\n"
	for i, c := range []*sseClient{a, b} {
		if got := c.next(t); got != want {
			t.Errorf("client %d got %q, want %q", i, got, want)
		}
	}

	a.close()
	waitFor(t, "disconnected subscriber removed", func() bool { return h.subscribers() == 1 })

	h.Publish("phone", []string{})
	if got := b.next(t); got != "event: phone\ndata: []\n" {
		t.Errorf("got %q", got)
	}
}

func TestHubPing(t *testing.T) {
	h := NewHub()
	h.ping = 10 * time.Millisecond
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close) // after the clients (cleanups run last-in first-out)

	c := connect(t, srv.URL)
	if got := c.next(t); got != ": ping\n" {
		t.Fatalf("got %q, want ping comment", got)
	}
}

// A subscriber that does not keep up is dropped; Publish never blocks.
func TestHubDropsSlowSubscriber(t *testing.T) {
	h := NewHub()
	ch, ok := h.subscribe()
	if !ok {
		t.Fatal("subscribe refused")
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < bufferSize+5; i++ {
			h.Publish("cart", i)
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Publish blocked on a slow subscriber")
	}
	if n := h.subscribers(); n != 0 {
		t.Fatalf("subscribers = %d, want 0", n)
	}
	n := 0
	for range ch { // closed after the buffered messages
		n++
	}
	if n != bufferSize {
		t.Fatalf("buffered %d messages, want %d", n, bufferSize)
	}
	h.unsubscribe(ch) // already removed: no double close
}

// The stream of a dropped subscriber ends, so that EventSource reconnects.
func TestHubDroppedStreamEnds(t *testing.T) {
	h := NewHub()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close) // after the clients (cleanups run last-in first-out)
	c := connect(t, srv.URL)

	h.mu.Lock()
	for ch := range h.subs {
		delete(h.subs, ch)
		close(ch)
	}
	h.mu.Unlock()

	errc := make(chan error, 1)
	go func() {
		_, err := c.r.ReadString('\n')
		errc <- err
	}()
	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("stream still open")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stream still open after 5 s")
	}
}

func TestHubClose(t *testing.T) {
	h := NewHub()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close) // after the clients (cleanups run last-in first-out)
	connect(t, srv.URL)

	h.Close()
	if n := h.subscribers(); n != 0 {
		t.Fatalf("subscribers = %d after Close", n)
	}
	h.Publish("cart", 1) // no panic on closed hub

	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status after Close = %d, want 503", resp.StatusCode)
	}
}

// The server's WriteTimeout must not cut long-lived streams.
func TestHubIgnoresServerWriteTimeout(t *testing.T) {
	h := NewHub()
	srv := httptest.NewUnstartedServer(h)
	srv.Config.WriteTimeout = 100 * time.Millisecond
	srv.Start()
	t.Cleanup(srv.Close) // after the clients (cleanups run last-in first-out)

	c := connect(t, srv.URL)
	time.Sleep(300 * time.Millisecond)
	h.Publish("cart", 1)
	if got := c.next(t); got != "event: cart\ndata: 1\n" {
		t.Fatalf("got %q", got)
	}
}
