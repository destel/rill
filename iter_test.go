package rill

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/destel/rill/internal/th"
)

func TestToSeq2(t *testing.T) {
	t.Run("nil", func(t *testing.T) {
		th.ExpectBlock(t, func(t *testing.T) {
			for range ToSeq2[int](nil) { //nolint:errcheck
			}
		})
	})

	th.RunSynctest(t, "normal", func(t *testing.T) {
		in := FromSlice([]int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, nil)
		in = replaceWithError(in, 5, fmt.Errorf("err5"))
		in = replaceWithError(in, 8, fmt.Errorf("err8"))

		out := ToSeq2(in)

		var outSlice []Item[int]
		for val, err := range out {
			if err != nil {
				outSlice = appendErr(outSlice, err)
				continue
			}
			outSlice = appendVal(outSlice, val)
		}

		th.ExpectDrainedChan(t, in)

		var expectedSlice []Item[int]
		expectedSlice = appendVal(expectedSlice, 1, 2, 3, 4)
		expectedSlice = appendErr(expectedSlice, fmt.Errorf("err5"))
		expectedSlice = appendVal(expectedSlice, 6, 7)
		expectedSlice = appendErr(expectedSlice, fmt.Errorf("err8"))
		expectedSlice = appendVal(expectedSlice, 9, 10)

		th.ExpectSlice(t, outSlice, expectedSlice)
	})

	th.RunSynctest(t, "value alongside error", func(t *testing.T) {
		in := make(chan Try[int], 1)
		in <- Try[int]{Value: 10, Error: fmt.Errorf("err")}
		close(in)

		var items []Try[int]
		for x, err := range ToSeq2(in) {
			items = append(items, Try[int]{Value: x, Error: err})
		}

		th.ExpectValue(t, len(items), 1)
		th.ExpectError(t, items[0].Error, "err")
		th.ExpectValue(t, items[0].Value, 0) // zeroed
	})

	th.RunSynctest(t, "early exit", func(t *testing.T) {
		in := FromSlice([]int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, nil)
		in = replaceWithError(in, 8, fmt.Errorf("err8"))
		in = th.DelayEach(in, 1*time.Second)

		out := ToSeq2(in)

		stopwatch := th.StartStopwatch()
		var outSlice []Item[int]
		for val, err := range out {
			if val == 5 {
				break
			}

			if err != nil {
				outSlice = appendErr(outSlice, err)
				continue
			}
			outSlice = appendVal(outSlice, val)
		}
		stopwatch.Stop()

		var expectedSlice []Item[int]
		expectedSlice = appendVal(expectedSlice, 1, 2, 3, 4)

		th.ExpectSlice(t, outSlice, expectedSlice)
		th.ExpectOpenChan(t, in)
		th.ExpectValue(t, stopwatch.Elapsed(), 5*time.Second)

		time.Sleep(24 * time.Hour) // eventually drained

		th.ExpectDrainedChan(t, in)
	})

	t.Run("never ranged", func(t *testing.T) {
		th.ExpectLeak(t, func(t *testing.T) {
			in := FromChan(th.FromRange(1, 21), nil)

			_ = ToSeq2(in)

			time.Sleep(24 * time.Hour) // not drained even eventually

			th.ExpectOpenChan(t, in)
		})
	})

	t.Run("unclosed", func(t *testing.T) {
		th.ExpectLeak(t, func(t *testing.T) {
			in := FromChan(th.FromRange(1, 21), nil)
			in = th.DontClose(in)

			out := ToSeq2(in)
			for range out { //nolint:errcheck
				break // early return immediately
			}
		})
	})

	th.RunSynctest(t, "context", func(t *testing.T) {
		ctx, scope := WithContext(t.Context())

		in := FromChan(th.FromRange(1, 11), nil)

		out := ToSeq2(in, scope)

		var outSlice []int
		for val := range out { //nolint:errcheck
			outSlice = append(outSlice, val)
		}

		th.ExpectSlice(t, outSlice, []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10})
		th.ExpectDrainedChan(t, in)
		th.ExpectCanceledContext(t, ctx)
	})

	th.RunSynctest(t, "ranged twice", func(t *testing.T) {
		// The options are opened once, at the call site: a spent iterator can be
		// ranged again and yields nothing.
		var applied int
		opt := sinkOptionFunc(func(*sinkOptions) { applied++ })

		in := FromChan(th.FromRange(1, 21), nil)
		out := ToSeq2(in, opt)

		for range out { //nolint:errcheck
		}
		second := 0
		for range out { //nolint:errcheck
			second++
		}

		th.ExpectValue(t, applied, 1)
		th.ExpectValue(t, second, 0)
		th.ExpectDrainedChan(t, in)
	})

	th.RunSynctest(t, "context (early cancellation)", func(t *testing.T) {
		ctx, scope := WithContext(t.Context())

		var stopwatch th.Stopwatch
		context.AfterFunc(ctx, stopwatch.Stop)

		in := FromChan(th.FromRange(1, 11), nil)
		in = th.DelayEach(in, 1*time.Second)

		out := ToSeq2(in, scope)

		stopwatch.Start()
		var outSlice []int
		for val := range out { //nolint:errcheck
			if val == 5 {
				break
			}
			outSlice = append(outSlice, val)
		}

		th.ExpectSlice(t, outSlice, []int{1, 2, 3, 4})
		th.ExpectDrainedChan(t, in)
		th.ExpectCanceledContext(t, ctx)
		th.ExpectValue(t, stopwatch.Elapsed(), 5*time.Second)
	})

	th.RunSynctest(t, "hooks", func(t *testing.T) {
		var appliedCnt, outcomeKnownCnt, settledCnt atomic.Int32

		opt := sinkOptionFunc(func(options *sinkOptions) {
			appliedCnt.Add(1)
			options.onOutcomeKnown = append(options.onOutcomeKnown, func() {
				outcomeKnownCnt.Add(1)
			})
			options.onSettled = append(options.onSettled, func() {
				settledCnt.Add(1)
			})
		})

		// Ranged to the end: the outcome and the settle land together
		in1 := FromChan(th.FromRange(0, 10), nil)
		for range ToSeq2(in1, opt) { //nolint:errcheck
		}
		th.ExpectValue(t, appliedCnt.Load(), 1)
		th.ExpectValue(t, outcomeKnownCnt.Load(), 1)
		th.ExpectValue(t, settledCnt.Load(), 1)

		// Broken early: the outcome lands at the break, the settle once the background drain is done
		in2 := FromChan(th.FromRange(0, 10), nil)
		in2 = th.DelayEach(in2, 1*time.Second)
		for range ToSeq2(in2, opt, opt) { //nolint:errcheck
			break
		}
		th.ExpectValue(t, appliedCnt.Load(), 3)
		th.ExpectValue(t, outcomeKnownCnt.Load(), 3)
		th.ExpectValue(t, settledCnt.Load(), 1)

		time.Sleep(10 * time.Second)
		synctest.Wait()
		th.ExpectValue(t, settledCnt.Load(), 3)
	})

	t.Run("context (never ranged)", func(t *testing.T) {
		th.ExpectLeak(t, func(t *testing.T) {
			ctx, scope := WithContext(t.Context())

			in := FromChan(th.FromRange(1, 21), nil)
			_ = ToSeq2(in, scope) // ignore the iterator

			time.Sleep(24 * time.Hour) // nothing happens, not even the cancel

			th.ExpectOpenChan(t, in)
			th.ExpectActiveContext(t, ctx)
		})
	})
}

func TestFromSeq(t *testing.T) {
	th.RunSynctest(t, "no error", func(t *testing.T) {
		in := slices.Values([]int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9})
		out := FromSeq(in, nil)

		outSlice := toItemSlice(out)

		var expectedSlice []Item[int]
		expectedSlice = appendVal(expectedSlice, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9)

		th.ExpectSlice(t, outSlice, expectedSlice)
	})

	th.RunSynctest(t, "error", func(t *testing.T) {
		in := slices.Values([]int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9})
		out := FromSeq(in, errors.New("some error"))

		outSlice := toItemSlice(out)

		var expectedSlice []Item[int]
		expectedSlice = appendErr(expectedSlice, errors.New("some error"))

		th.ExpectSlice(t, outSlice, expectedSlice)
	})

	t.Run("error with nil iterator", func(t *testing.T) {
		out := FromSeq[int](nil, errors.New("some error"))

		outSlice := toItemSlice(out)

		var expectedSlice []Item[int]
		expectedSlice = appendErr(expectedSlice, errors.New("some error"))

		th.ExpectSlice(t, outSlice, expectedSlice)
	})
}

func TestFromSeq2(t *testing.T) {
	th.RunSynctest(t, "normal", func(t *testing.T) {
		// generate from 0 to 9, and when the value is  5, yield error
		gen := func(yield func(x int, err error) bool) {
			for i := range 10 {
				var err error

				if i == 5 {
					err = fmt.Errorf("err5")
				}
				if !yield(i, err) {
					break
				}
			}
		}

		out := FromSeq2(gen)
		outSlice := toItemSlice(out)

		var expectedSlice []Item[int]
		expectedSlice = appendVal(expectedSlice, 0, 1, 2, 3, 4)
		expectedSlice = appendErr(expectedSlice, fmt.Errorf("err5"))
		expectedSlice = appendVal(expectedSlice, 6, 7, 8, 9)

		th.ExpectSlice(t, outSlice, expectedSlice)
	})
}
