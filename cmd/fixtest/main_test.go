package main

import (
	"sync"
	"sync/atomic"
	"testing"
)

func TestCertificationClientOrderIDsAreUniqueConcurrently(t *testing.T) {
	client := &certificationClient{idPrefix: "test-run"}
	var seen sync.Map
	var duplicate atomic.Bool
	var workers sync.WaitGroup

	for index := 0; index < 1000; index++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			id := client.nextClientOrderID("ORD")
			if _, alreadySeen := seen.LoadOrStore(id, struct{}{}); alreadySeen {
				duplicate.Store(true)
			}
		}()
	}
	workers.Wait()

	if duplicate.Load() {
		t.Fatal("certification ID generator produced a duplicate")
	}
}
