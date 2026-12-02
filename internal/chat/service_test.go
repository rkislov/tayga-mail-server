package chat

import (
	"strconv"
	"testing"
)

func TestSubscriberCleanup(t *testing.T) {
	s := &Service{subscribers: make(map[chan Event]struct{})}
	ch, cleanup := s.Subscribe()
	cleanup()
	cleanup()
	if _, ok := <-ch; ok {
		t.Fatal("closed subscriber still active")
	}
	if len(s.subscribers) != 0 {
		t.Fatal("subscriber retained")
	}
}

func TestSlowSubscriberBoundDoesNotCloseHealthyStream(t *testing.T) {
	s := &Service{subscribers: make(map[chan Event]struct{})}
	slow, stopSlow := s.Subscribe()
	defer stopSlow()
	fast, stopFast := s.Subscribe()
	defer stopFast()
	for i := 0; i < 65; i++ {
		if err := s.publishLocal(Event{Post: Post{Message: strconv.Itoa(i)}}); err != nil {
			t.Fatal(err)
		}
		if got, ok := <-fast; !ok || got.Post.Message != strconv.Itoa(i) {
			t.Fatalf("healthy stream lost event %d", i)
		}
	}
	n := 0
	for event := range slow {
		if event.Post.Message != strconv.Itoa(n) {
			t.Fatal("queued event order changed")
		}
		n++
	}
	if n != 64 {
		t.Fatalf("slow queue retained %d events, want original bound64", n)
	}
	if len(s.subscribers) != 1 {
		t.Fatal("slow subscriber retained or healthy subscriber removed")
	}
}
