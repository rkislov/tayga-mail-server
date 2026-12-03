package chat

import (
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
)

func TestPublishedPostEncodingSharedAndEventScoped(t *testing.T) {
	service := &Service{subscribers: make(map[chan Event]struct{})}
	first, stopFirst := service.Subscribe()
	defer stopFirst()
	second, stopSecond := service.Subscribe()
	defer stopSecond()
	original := Event{Post: Post{ID: "same-post-id", Message: "original", Props: map[string]any{"k": "original"}, Attachments: []Attachment{{ID: "file", Name: "original.png"}}}}
	if err := service.publishLocal(original); err != nil {
		t.Fatal(err)
	}
	original.Post.Props["k"] = "changed by publisher"
	original.Post.Attachments[0].Name = "changed.png"
	a, b := <-first, <-second
	// Changing a subscriber's value fields must not change the stored snapshot.
	a.Post.Message = "changed by subscriber"
	var calls atomic.Int64
	encode := func(p Post) (string, error) {
		calls.Add(1)
		return p.Message + ":" + p.Props["k"].(string) + ":" + p.Attachments[0].Name, nil
	}
	const readers = 2000
	start := make(chan struct{})
	results := make(chan string, readers)
	var wg sync.WaitGroup
	for i := 0; i < readers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			event := a
			if i%2 == 0 {
				event = b
			}
			value, err := event.EncodePost("fixture.v1", encode)
			if err != nil {
				results <- err.Error()
			} else {
				results <- value
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(results)
	for got := range results {
		if got != "original:original:original.png" {
			t.Fatal("snapshot changed", got)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("encoded %d times for %d recipients", calls.Load(), readers)
	}
	rawBefore, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	other, err := b.EncodePost("fixture.v2", func(p Post) (string, error) { return "second format", nil })
	if err != nil || other != "second format" {
		t.Fatal("format collision", other, err)
	}
	rawAfter, err := json.Marshal(b)
	if err != nil || string(rawBefore) != string(rawAfter) {
		t.Fatal("local encodings leaked into bus JSON", err)
	}
	// The ID is deliberately unchanged: a new publication must encode anew.
	original.Post.Message = "next publication"
	if err := service.publishLocal(original); err != nil {
		t.Fatal(err)
	}
	c := <-first
	<-second
	got, err := c.EncodePost("fixture.v1", encode)
	if err != nil || got != "next publication:changed by publisher:changed.png" || calls.Load() != 2 {
		t.Fatal("encoding reused across publications", got, calls.Load(), err)
	}
}

func TestPostEncodingErrorAndUnpublishedFallback(t *testing.T) {
	event := Event{Post: Post{Message: "snapshot"}, encodings: &eventPostEncodings{post: Post{Message: "snapshot"}}}
	want := errors.New("fixture encoding error")
	calls := 0
	for range 4 {
		value, err := event.EncodePost("bad-format", func(Post) (string, error) { calls++; return "", want })
		if value != "" || !errors.Is(err, want) {
			t.Fatal("encoding error lost", value, err)
		}
	}
	if calls != 1 {
		t.Fatal("failed encoding repeated", calls)
	}
	unpublished := Event{Post: Post{Message: "direct"}}
	value, err := unpublished.EncodePost("fixture", func(p Post) (string, error) { return p.Message, nil })
	if err != nil || value != "direct" {
		t.Fatal("unpublished fallback changed", value, err)
	}
}

func TestPostEncodingConcurrentFormats(t *testing.T) {
	event := Event{encodings: &eventPostEncodings{post: Post{Message: "snapshot"}}}
	var calls [7]atomic.Int64
	const readers = 2000
	start := make(chan struct{})
	results := make(chan bool, readers)
	var wg sync.WaitGroup
	for i := 0; i < readers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			index := i % len(calls)
			format := strconv.Itoa(index)
			got, err := event.EncodePost(format, func(p Post) (string, error) { calls[index].Add(1); return format + ":" + p.Message, nil })
			results <- err == nil && got == format+":snapshot"
		}(i)
	}
	close(start)
	wg.Wait()
	close(results)
	for ok := range results {
		if !ok {
			t.Fatal("concurrent format collision")
		}
	}
	for i := range calls {
		if n := calls[i].Load(); n != 1 {
			t.Fatalf("format %d encoded %d times", i, n)
		}
	}
}

func TestRegisteredPostEncodingPreparedBeforeFanout(t *testing.T) {
	service := &Service{subscribers: make(map[chan Event]struct{})}
	events, stop := service.Subscribe()
	defer stop()
	calls := 0
	service.RegisterPostEncoding("fixture", func(p Post) (string, error) { calls++; return "first:" + p.Message, nil })
	if err := service.publishLocal(Event{Post: Post{Message: "snapshot"}}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatal("encoding not prepared before fanout", calls)
	}
	event := <-events
	service.RegisterPostEncoding("fixture", func(p Post) (string, error) { return "second:" + p.Message, nil })
	value, err := event.EncodePost("fixture", func(Post) (string, error) { t.Fatal("recipient performed serialization"); return "", nil })
	if err != nil || value != "first:snapshot" {
		t.Fatal("registration changed an in-flight event", value, err)
	}
	if err := service.publishLocal(Event{Post: Post{Message: "next"}}); err != nil {
		t.Fatal(err)
	}
	next := <-events
	value, err = next.EncodePost("fixture", func(Post) (string, error) { t.Fatal("next recipient performed serialization"); return "", nil })
	if err != nil || value != "second:next" {
		t.Fatal("new publication missed updated encoder", value, err)
	}
}
