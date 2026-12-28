package ws

import "time"

// bucket is the message limit of one socket: a token bucket, in memory. It
// holds messageBurst tokens, and fills up again at messageBurst every
// messageWindow; each message takes one. Only the socket's reader uses it,
// so it needs no lock.
type bucket struct {
	tokens float64
	last   time.Time // when allow last ran; zero: never
}

// allow reports whether one more message may come at now, and takes its
// token if so.
func (b *bucket) allow(now time.Time) bool {
	if b.last.IsZero() {
		b.tokens = messageBurst
	} else {
		refill := now.Sub(b.last).Seconds() * messageBurst / messageWindow.Seconds()
		b.tokens = min(messageBurst, b.tokens+refill)
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
