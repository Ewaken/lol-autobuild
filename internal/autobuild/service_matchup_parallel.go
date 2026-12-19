package autobuild

import (
	"context"
	"sync"

	"golang.org/x/sync/errgroup"
)

const matchupRequestLimit = 4

// matchupRunner bounds concurrent Coachless requests and keeps the lowest-rank
// error so parallel stages still report failures in the former sequential order.
type matchupRunner struct {
	parent context.Context
	group  *errgroup.Group

	mu       sync.Mutex
	bestRank int
	bestErr  error
	cancels  map[int]context.CancelFunc
}

func newMatchupRunner(parent context.Context) *matchupRunner {
	group := &errgroup.Group{}
	group.SetLimit(matchupRequestLimit)

	return &matchupRunner{
		parent:  parent,
		group:   group,
		cancels: make(map[int]context.CancelFunc),
	}
}

func (r *matchupRunner) call(rank int, fn func(context.Context) error) error {
	if err := r.parent.Err(); err != nil {
		return err
	}

	r.mu.Lock()
	if r.bestErr != nil && rank > r.bestRank {
		err := r.bestErr
		r.mu.Unlock()
		return err
	}
	taskCtx, cancel := context.WithCancel(r.parent)
	r.cancels[rank] = cancel
	r.mu.Unlock()

	defer func() {
		r.mu.Lock()
		delete(r.cancels, rank)
		r.mu.Unlock()
		cancel()
	}()

	done := make(chan error, 1)
	r.group.Go(func() error {
		if err := taskCtx.Err(); err != nil {
			done <- err
			return nil
		}
		done <- fn(taskCtx)
		return nil
	})

	err := <-done
	if err != nil {
		r.record(rank, err)
	}
	return err
}

func (r *matchupRunner) fail(rank int, err error) error {
	r.record(rank, err)
	return err
}

func (r *matchupRunner) result() error {
	if err := r.parent.Err(); err != nil {
		return err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	return r.bestErr
}

func (r *matchupRunner) record(rank int, err error) {
	if r.parent.Err() != nil {
		return
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if r.bestErr != nil && rank >= r.bestRank {
		return
	}
	r.bestErr = err
	r.bestRank = rank
	for taskRank, cancel := range r.cancels {
		if taskRank > rank {
			cancel()
		}
	}
}
