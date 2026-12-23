package mock

import (
	"context"
	"fmt"
)

// IncrCounter adds count to a counter. As on the real engines, a counter
// that does not exist yet becomes start+count-1: start is the value the
// first increment of 1 yields.
func (m *Mock) IncrCounter(ctx context.Context, counterTable, key string, start, count int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.counters == nil {
		return errClosed
	}

	counterKey := fmt.Sprintf("%s:%s", counterTable, key)

	if _, exists := m.counters[counterKey]; !exists {
		m.counters[counterKey] = start - 1
	}

	m.counters[counterKey] += count
	return nil
}

// DecrCounter subtracts count from a counter. As on the real engines, a
// counter that does not exist is left alone.
func (m *Mock) DecrCounter(ctx context.Context, counterTable, key string, count int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.counters == nil {
		return errClosed
	}

	counterKey := fmt.Sprintf("%s:%s", counterTable, key)

	if _, exists := m.counters[counterKey]; exists {
		m.counters[counterKey] -= count
	}
	return nil
}

// GetCounter gets the current counter value; a counter that does not exist
// reads 0.
func (m *Mock) GetCounter(ctx context.Context, counterTable, key string) (int64, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.counters == nil {
		return 0, errClosed
	}

	counterKey := fmt.Sprintf("%s:%s", counterTable, key)

	if value, exists := m.counters[counterKey]; exists {
		return value, nil
	}

	return 0, nil
}
