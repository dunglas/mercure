package mercure

const (
	minUpdateQueueSize = 8
	// maxIdleUpdateQueueSize bounds the buffer an emptied queue keeps, so that a burst doesn't pin memory.
	maxIdleUpdateQueueSize = 64
)

// updateQueue is a FIFO ring buffer that grows on demand.
type updateQueue struct {
	buf  []*Update
	head int
	len  int
}

func (q *updateQueue) push(u *Update) {
	if q.len == len(q.buf) {
		q.grow()
	}

	q.buf[(q.head+q.len)%len(q.buf)] = u
	q.len++
}

func (q *updateQueue) pop() (*Update, bool) {
	if q.len == 0 {
		return nil, false
	}

	u := q.buf[q.head]
	q.buf[q.head] = nil
	q.head = (q.head + 1) % len(q.buf)
	q.len--

	if q.len == 0 {
		q.head = 0

		if len(q.buf) > maxIdleUpdateQueueSize {
			q.buf = nil
		}
	}

	return u, true
}

func (q *updateQueue) grow() {
	buf := make([]*Update, max(minUpdateQueueSize, 2*len(q.buf)))
	n := copy(buf, q.buf[q.head:])
	copy(buf[n:], q.buf[:q.head])

	q.buf = buf
	q.head = 0
}
