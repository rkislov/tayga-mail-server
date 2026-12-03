package chat

import (
	"sync"
	"sync/atomic"
)

type postEncoder struct {
	format string
	encode func(Post) (string, error)
}

// RegisterPostEncoding prepares a recipient-independent representation before
// fanout. Register during adapter setup. Reconfiguration affects future events
// only; copy-on-write keeps in-flight publications independent of registration.
func (s *Service) RegisterPostEncoding(format string, encode func(Post) (string, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := append([]postEncoder(nil), s.postEncoders...)
	for i := range next {
		if next[i].format == format {
			next[i].encode = encode
			s.postEncoders = next
			return
		}
	}
	s.postEncoders = append(next, postEncoder{format: format, encode: encode})
}

type eventPostEncoding struct {
	format string
	next   *eventPostEncoding // immutable after publication
	once   sync.Once
	value  string
	err    error
}
type eventPostEncodings struct {
	post  Post
	first atomic.Pointer[eventPostEncoding]
}

// Formats are few and internal (normally just Mattermost v4). Entries are
// never removed during the event lifetime. The common path only reads an
// immutable entry; thousands of recipients do not contend on a shared mutex.
func (c *eventPostEncodings) entry(format string) *eventPostEncoding {
	var candidate *eventPostEncoding
	for {
		head := c.first.Load()
		for entry := head; entry != nil; entry = entry.next {
			if entry.format == format {
				return entry
			}
		}
		if candidate == nil {
			candidate = &eventPostEncoding{format: format}
		}
		candidate.next = head
		if c.first.CompareAndSwap(head, candidate) {
			return candidate
		}
	}
}

// EncodePost encodes the immutable published post once per format on this
// backend. Copies delivered to subscribers share that result (including an
// encoding error). A later publication always has a new scope, even for the
// same post ID. No authorization or recipient data belongs in an encoding.
//
// The format must name a deterministic representation, not a user or policy.
// The encoder must not mutate its input. Strings keep the shared result
// immutable. An unpublished Event without a scope is encoded directly.
func (e Event) EncodePost(format string, encode func(Post) (string, error)) (string, error) {
	cache := e.encodings
	if cache == nil {
		return encode(e.Post)
	}
	entry := cache.entry(format)
	entry.once.Do(func() { entry.value, entry.err = encode(cache.post) })
	return entry.value, entry.err
}
