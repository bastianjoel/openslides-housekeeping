package housekeeping

import "sync"

// forEachBounded runs fn for every index and item in items using at most limit
// concurrent goroutines.
func forEachBounded[T any](items []T, limit int, fn func(idx int, item T)) {
	if len(items) == 0 {
		return
	}
	if limit < 1 {
		limit = 1
	}
	sem := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for idx, item := range items {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			fn(idx, item)
		})
	}
	wg.Wait()
}
