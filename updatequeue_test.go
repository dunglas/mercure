package mercure

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpdateQueue(t *testing.T) {
	t.Parallel()

	var q updateQueue

	_, ok := q.pop()
	assert.False(t, ok)
	assert.Nil(t, q.buf)

	// Wrap around before growing, so that growth must reorder the ring.
	next, want := 0, 0

	for range 5 {
		q.push(&Update{ID: strconv.Itoa(next)})
		next++
	}

	for range 3 {
		u, ok := q.pop()
		require.True(t, ok)
		assert.Equal(t, strconv.Itoa(want), u.ID)
		want++
	}

	for range 100 {
		q.push(&Update{ID: strconv.Itoa(next)})
		next++
	}

	assert.Equal(t, 102, q.len)

	for q.len > 0 {
		u, _ := q.pop()
		assert.Equal(t, strconv.Itoa(want), u.ID)
		want++
	}

	assert.Equal(t, want, next)
	assert.Nil(t, q.buf, "a drained queue releases a large buffer")

	q.push(&Update{})
	q.pop()
	assert.Len(t, q.buf, minUpdateQueueSize, "a drained queue keeps a small buffer")
}
