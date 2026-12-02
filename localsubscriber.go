package mercure

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"uuid"
)

// LocalSubscriber represents a client subscribed to a list of topics on the current hub.
type LocalSubscriber struct {
	Subscriber

	disconnected        atomic.Bool
	queue               updateQueue
	notify              chan struct{}
	out                 chan *Update
	mutex               sync.Mutex
	responseLastEventID chan string
	ready               atomic.Bool
	// legacyClient marks a 0.x client served under protocol compatibility.
	legacyClient       bool
	liveQueue          []*Update
	subscriptionPermit *subscriptionPermit
	clientIP           string
}

// outBufferLength is the number of pending updates that disconnects a subscriber.
const outBufferLength = 1000

// NewLocalSubscriber creates a new subscriber.
func NewLocalSubscriber(lastEventID string, logger *slog.Logger, topicMatcherStore *TopicMatcherStore) *LocalSubscriber {
	id := "urn:uuid:" + uuid.NewV4().String()
	s := &LocalSubscriber{
		Subscriber:          *NewSubscriber(logger, topicMatcherStore),
		responseLastEventID: make(chan string, 1),
		notify:              make(chan struct{}, 1),
	}

	s.ID = id
	s.EscapedID = escapeSubscriptionSegment(id)
	s.RequestLastEventID = lastEventID
	s.RequestLastEventIDSet = lastEventID != ""

	return s
}

// Dispatch an update to the subscriber.
// Security checks must (topics matching) be done before calling Dispatch,
// for instance by calling Match.
func (s *LocalSubscriber) Dispatch(ctx context.Context, u *Update, fromHistory bool) bool {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	if s.disconnected.Load() {
		return false
	}

	if !fromHistory && !s.ready.Load() {
		// Ready would drop a queue that no longer fits, so stop buffering it now.
		if len(s.liveQueue) >= outBufferLength-s.pending() {
			s.handleFullChan(ctx)

			return false
		}

		s.liveQueue = append(s.liveQueue, u)

		return true
	}

	if !s.push(u) {
		s.handleFullChan(ctx)

		return false
	}

	return true
}

// Ready flips the ready flag to true and flushes queued live updates returning number of events flushed.
func (s *LocalSubscriber) Ready(ctx context.Context) (n int) {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	if s.disconnected.Load() || s.ready.Load() {
		return 0
	}

	for _, u := range s.liveQueue {
		if !s.push(u) {
			s.ready.Store(true)
			s.handleFullChan(ctx)
			s.liveQueue = nil

			return n
		}

		n++
	}

	s.ready.Store(true)
	s.liveQueue = nil

	return n
}

// Notify returns a channel that receives a value when updates are queued, and
// is closed once the subscriber is disconnected. Updates queued before the
// disconnection can still be read with Next.
func (s *LocalSubscriber) Notify() <-chan struct{} {
	return s.notify
}

// Pending returns the number of queued updates.
func (s *LocalSubscriber) Pending() int {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	return s.pending()
}

// Next removes and returns the oldest queued update. It returns false if the queue is empty.
func (s *LocalSubscriber) Next() (*Update, bool) {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	return s.queue.pop()
}

// Receive returns a chan when incoming updates are dispatched.
// It must not be mixed with Next.
//
// Deprecated: use Notify, Pending and Next, which don't hold a buffer of
// 1,000 updates per subscriber.
func (s *LocalSubscriber) Receive() <-chan *Update {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	if s.out == nil {
		s.out = make(chan *Update, outBufferLength)

		for u, ok := s.queue.pop(); ok; u, ok = s.queue.pop() {
			s.out <- u
		}

		if s.disconnected.Load() {
			close(s.out)
		}
	}

	return s.out
}

// HistoryDispatched must be called when all messages coming from the history have been dispatched.
func (s *LocalSubscriber) HistoryDispatched(responseLastEventID string) {
	s.responseLastEventID <- responseLastEventID
}

// Disconnect disconnects the subscriber.
func (s *LocalSubscriber) Disconnect() {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	s.doDisconnect()
}

// renotify signals the updates a batch left queued, as Notify only signals new ones.
func (s *LocalSubscriber) renotify() {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	if s.disconnected.Load() || s.pending() == 0 {
		return
	}

	select {
	case s.notify <- struct{}{}:
	default:
	}
}

func (s *LocalSubscriber) pending() int {
	if s.out != nil {
		return len(s.out)
	}

	return s.queue.len
}

// push queues u, and returns false if outBufferLength updates are already pending.
func (s *LocalSubscriber) push(u *Update) bool {
	if s.out != nil {
		select {
		case s.out <- u:
			return true
		default:
			return false
		}
	}

	if s.queue.len >= outBufferLength {
		return false
	}

	s.queue.push(u)

	select {
	case s.notify <- struct{}{}:
	default:
	}

	return true
}

// handleFullChan disconnects the subscriber when too many updates are pending.
func (s *LocalSubscriber) handleFullChan(ctx context.Context) {
	s.doDisconnect()

	if s.logger.Enabled(ctx, slog.LevelInfo) {
		s.logger.LogAttrs(ctx, slog.LevelInfo, "Subscriber unable to receive updates fast enough")
	}
}

func (s *LocalSubscriber) doDisconnect() {
	if s.disconnected.Load() {
		return // already disconnected
	}

	s.disconnected.Store(true)
	close(s.notify)

	if s.out != nil {
		close(s.out)
	}
}
