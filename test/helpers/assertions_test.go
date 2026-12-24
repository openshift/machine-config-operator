package helpers

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	fakeclientimagev1 "github.com/openshift/client-go/image/clientset/versioned/fake"
	fakeclientmachineconfigv1 "github.com/openshift/client-go/machineconfiguration/clientset/versioned/fake"
	"github.com/stretchr/testify/assert"
	fakecorev1client "k8s.io/client-go/kubernetes/fake"
)

type mockTesting struct {
	failed          bool
	isFailNowCalled bool
	isHelperCalled  bool
	isErrorfCalled  bool
	cleanupFunc     func()
	errorfFormat    string
	errorfArgs      []interface{}
}

func (m *mockTesting) Errorf(format string, args ...interface{}) {
	m.isErrorfCalled = true
	m.errorfFormat = format
	m.errorfArgs = args
}

func (m *mockTesting) Helper()          { m.isHelperCalled = true }
func (m *mockTesting) FailNow()         { m.isFailNowCalled = true }
func (m *mockTesting) Cleanup(f func()) { m.cleanupFunc = f }
func (m *mockTesting) Failed() bool     { return m.failed }

// failureMessage renders what the assertion reported. Every polling failure
// sets isFailNowCalled, so that flag alone cannot tell a timeout apart from
// exhausted attempts; the reported error can.
func (m *mockTesting) failureMessage() string {
	return fmt.Sprintf(m.errorfFormat, m.errorfArgs...)
}

// Each subtest runs in a synctest bubble: the clock is fake and time only
// advances when every goroutine in the bubble is durably blocked, so polling
// assertions complete in microseconds of real time and their virtual
// durations are exact. t.Parallel stays outside the bubble; the clients and
// contexts are created inside it.
func TestAssertions(t *testing.T) {
	t.Parallel()

	t.Run("Reaches the desired state with Now", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			a, mock := getAssertionsForTest()
			start := time.Now()

			a = a.Now()
			assert.False(t, a.poll)
			assert.Nil(t, a.ctx)
			assert.Equal(t, a.timeout, time.Duration(0))

			a.PodDoesNotExist("nonexistent-pod")
			assert.False(t, mock.isFailNowCalled)
			assert.Equal(t, time.Duration(0), time.Since(start))
		})
	})

	t.Run("Reaches the desired state in a single attempt", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			a, mock := getAssertionsForTest()
			start := time.Now()

			a = a.WithMaxAttempts(1)
			assert.True(t, a.poll)
			assert.Nil(t, a.ctx)
			assert.Equal(t, a.timeout, time.Duration(0))
			assert.Equal(t, a.maxAttempts, 1)

			a.PodDoesNotExist("nonexistent-pod")
			assert.False(t, mock.isFailNowCalled)
			assert.Equal(t, time.Duration(0), time.Since(start))
			assert.Equal(t, a.pollCount, 1)
		})
	})

	t.Run("Fails immediately with Now", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			a, mock := getAssertionsForTest()
			start := time.Now()

			a = a.Now()
			assert.False(t, a.poll)
			assert.Nil(t, a.ctx)
			assert.Equal(t, a.timeout, time.Duration(0))

			a.PodExists("nonexistent-pod")
			assert.True(t, mock.isFailNowCalled)
			assert.Equal(t, time.Duration(0), time.Since(start))
		})
	})

	t.Run("Polls with timeout", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			timeout := time.Millisecond * 5
			a, mock := getAssertionsForTest()
			start := time.Now()
			a = a.WithTimeout(timeout)
			assert.Equal(t, a.timeout, timeout)
			assert.True(t, a.poll)
			assert.Nil(t, a.ctx)

			a.PodExists("nonexistent-pod")
			assert.Equal(t, timeout, time.Since(start))
			assert.True(t, mock.isFailNowCalled)
			assert.Contains(t, mock.failureMessage(), "context deadline exceeded")
		})
	})

	t.Run("Polls at interval with timeout", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			interval := time.Millisecond

			a, mock := getAssertionsForTest()
			start := time.Now()

			a = a.WithPollInterval(interval)
			assert.Equal(t, a.pollInterval, interval)
			assert.True(t, a.poll)

			a = a.WithTimeout(time.Millisecond * 5)
			assert.Equal(t, a.pollInterval, interval)
			assert.Equal(t, a.timeout, time.Millisecond*5)

			a.PodExists("nonexistent-pod")
			assert.Equal(t, time.Millisecond*5, time.Since(start))
			assert.True(t, mock.isFailNowCalled)
			assert.Contains(t, mock.failureMessage(), "context deadline exceeded")
		})
	})

	t.Run("Polls at interval with max attempts reached", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			interval := time.Millisecond

			// The attempt counter has to be the only stop condition that can fire,
			// so give the timeout far more room than the handful of one millisecond
			// polls this needs. With the fake clock the timeout never races the
			// counter, no matter how far apart the two are.
			timeout := 10 * time.Second

			a, mock := getAssertionsForTest()
			start := time.Now()

			a = a.WithPollInterval(interval)
			assert.Equal(t, a.pollInterval, interval)
			assert.True(t, a.poll)

			a = a.WithTimeout(timeout)
			assert.Equal(t, a.pollInterval, interval)
			assert.Equal(t, a.timeout, timeout)

			a = a.WithMaxAttempts(2)
			assert.Equal(t, a.maxAttempts, 2)
			assert.True(t, a.keepCount)
			assert.Equal(t, a.pollInterval, interval)
			assert.True(t, a.poll)

			a.PodExists("nonexistent-pod")

			assert.True(t, mock.isFailNowCalled)
			assert.Equal(t, 2, a.pollCount)
			assert.Contains(t, mock.failureMessage(), "max attempts 2 has been reached")
			// One immediate poll on entry plus one poll on each of the
			// two interval ticks before the max attempt error is injected.
			assert.Equal(t, 2*interval, time.Since(start))
		})
	})

	t.Run("Runs and is canceled with a context", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			// The parent deadline is the stop condition under test, so keep it well
			// clear of the child timeout.
			parentDeadline := 50 * time.Millisecond
			childTimeout := 10 * time.Second

			start := time.Now()
			ctx, cancel := context.WithTimeout(context.Background(), parentDeadline)
			defer cancel()

			a, mock := getAssertionsForTest()

			a = a.WithContext(ctx)
			assert.Equal(t, a.ctx, ctx)

			a = a.WithTimeout(childTimeout)
			assert.Equal(t, a.timeout, childTimeout)

			a.PodExists("nonexistent-pod")
			elapsed := time.Since(start)

			assert.True(t, mock.isFailNowCalled)
			// Polled until the parent was done rather than failing outright, and
			// stopped there instead of running out the much longer child timeout.
			assert.Equal(t, parentDeadline, elapsed)
			assert.Contains(t, mock.failureMessage(), "context deadline exceeded")
		})
	})
}

func TestAssertionsChains(t *testing.T) {
	t.Parallel()

	t.Run("Are immutable", func(t *testing.T) {
		t.Parallel()

		a := getAssertionsForTestWithRealT(t)

		b := a.WithMaxAttempts(5)
		assert.Equal(t, 0, a.maxAttempts)
		assert.Equal(t, 5, b.maxAttempts)
		assert.NotEqual(t, a, b)
	})

	t.Run("Preserve polling options as each new option is added", func(t *testing.T) {
		t.Parallel()

		a := getAssertionsForTestWithRealT(t)

		a = a.WithMaxAttempts(5)
		assert.Equal(t, 5, a.maxAttempts)
		assert.True(t, a.poll)

		a = a.WithPollInterval(time.Millisecond)
		assert.Equal(t, 5, a.maxAttempts)
		assert.True(t, a.poll)
		assert.Equal(t, time.Millisecond, a.pollInterval)

		a = a.WithMaxAttempts(5)
		assert.Equal(t, 5, a.maxAttempts)
		assert.True(t, a.poll)
		assert.Equal(t, time.Millisecond, a.pollInterval)
		assert.Equal(t, 5, a.maxAttempts)
		assert.True(t, a.keepCount)

		a = a.WithTimeout(time.Millisecond * 5)
		assert.Equal(t, 5, a.maxAttempts)
		assert.True(t, a.poll)
		assert.Equal(t, time.Millisecond, a.pollInterval)
		assert.Equal(t, 5, a.maxAttempts)
		assert.True(t, a.keepCount)
		assert.Equal(t, time.Millisecond*5, a.timeout)

		a = a.Eventually()
		assert.Equal(t, 5, a.maxAttempts)
		assert.True(t, a.poll)
		assert.Equal(t, time.Millisecond, a.pollInterval)
		assert.Equal(t, 5, a.maxAttempts)
		assert.True(t, a.keepCount)
		assert.Equal(t, time.Millisecond*5, a.timeout)

		ctx := context.Background()

		a = a.WithContext(ctx)
		assert.Equal(t, 5, a.maxAttempts)
		assert.True(t, a.poll)
		assert.Equal(t, time.Millisecond, a.pollInterval)
		assert.Equal(t, 5, a.maxAttempts)
		assert.Equal(t, time.Millisecond*5, a.timeout)
		assert.True(t, a.keepCount)
		assert.Equal(t, ctx, a.ctx)
	})

	t.Run("Poll counts are not preserved but max attempts are", func(t *testing.T) {
		t.Parallel()

		a := getAssertionsForTestWithRealT(t)

		a = a.WithMaxAttempts(5)
		assert.Equal(t, 5, a.maxAttempts)
		assert.True(t, a.poll)
		assert.True(t, a.keepCount)

		a.pollCount = 3

		a = a.WithTimeout(time.Millisecond)
		assert.Equal(t, 5, a.maxAttempts)
		assert.True(t, a.poll)
		assert.True(t, a.keepCount)
		assert.Equal(t, 0, a.pollCount)
	})

	t.Run("Now clears all poll options", func(t *testing.T) {
		t.Parallel()

		a := getAssertionsForTestWithRealT(t)

		a = a.Eventually().WithTimeout(time.Millisecond).WithMaxAttempts(5).Now()
		assert.Equal(t, 0, a.maxAttempts)
		assert.False(t, a.keepCount)
		assert.False(t, a.poll)
	})

	t.Run("Now clears all poll options but keeps context", func(t *testing.T) {
		t.Parallel()

		a := getAssertionsForTestWithRealT(t)

		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)

		a = a.Eventually().WithTimeout(time.Millisecond).WithMaxAttempts(5).WithContext(ctx).Now()

		assert.Equal(t, 0, a.maxAttempts)
		assert.False(t, a.keepCount)
		assert.False(t, a.poll)
		assert.Equal(t, a.ctx, ctx)
	})

	t.Run("Eventually overrides Now but keeps context", func(t *testing.T) {
		t.Parallel()

		a := getAssertionsForTestWithRealT(t)

		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)

		a = a.Now().Eventually().WithTimeout(time.Millisecond).WithMaxAttempts(5).WithContext(ctx)
		assert.Equal(t, 5, a.maxAttempts)
		assert.True(t, a.keepCount)
		assert.True(t, a.poll)
		assert.Equal(t, a.ctx, ctx)
	})
}

func getAssertionsForTest() (*Assertions, *mockTesting) {
	mock := &mockTesting{}
	kubeclient := fakecorev1client.NewSimpleClientset()
	mcfgclient := fakeclientmachineconfigv1.NewSimpleClientset()
	imageclient := fakeclientimagev1.NewSimpleClientset()
	a := Assert(mock, kubeclient, mcfgclient, imageclient)

	return a, mock
}

func getAssertionsForTestWithRealT(t *testing.T) *Assertions {
	kubeclient := fakecorev1client.NewSimpleClientset()
	mcfgclient := fakeclientmachineconfigv1.NewSimpleClientset()
	imageclient := fakeclientimagev1.NewSimpleClientset()
	return Assert(t, kubeclient, mcfgclient, imageclient)
}
