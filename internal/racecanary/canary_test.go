//go:build racecanary

package racecanary

import (
	"sync"
	"testing"
)

// TestTheCounterRaces increments one int from two goroutines with no lock. Run
// under -race it must FAIL with a DATA RACE report; verify.sh asserts exactly
// that. If this test ever passes under -race, the lane has stopped detecting.
func TestTheCounterRaces(t *testing.T) {
	var n int
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 1000; j++ {
				n++
			}
		}()
	}
	wg.Wait()
	_ = n
}
