package app

import (
	"context"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	writeFenceRetryAfterSeconds        = "5"
	writeFenceErrorCode                = "service_upgrading"
	writeFenceErrorMessage             = "Service upgrade in progress; please retry shortly"
	defaultWriteFencePollPeriod        = 100 * time.Millisecond
	defaultDeferredWorkerMaxAttempts   = 5
	defaultDeferredWorkerInitialDelay  = 250 * time.Millisecond
	defaultDeferredWorkerMaxRetryDelay = 4 * time.Second
)

type writeFenceRetryPolicy struct {
	maxAttempts  int
	initialDelay time.Duration
	maxDelay     time.Duration
}

func (p writeFenceRetryPolicy) normalized() writeFenceRetryPolicy {
	if p.maxAttempts <= 0 {
		p.maxAttempts = defaultDeferredWorkerMaxAttempts
	}
	if p.initialDelay <= 0 {
		p.initialDelay = defaultDeferredWorkerInitialDelay
	}
	if p.maxDelay <= 0 {
		p.maxDelay = defaultDeferredWorkerMaxRetryDelay
	}
	if p.maxDelay < p.initialDelay {
		p.maxDelay = p.initialDelay
	}
	return p
}

func writeFenceActive(fenceFile string) bool {
	if fenceFile == "" {
		return false
	}
	_, err := os.Stat(fenceFile)
	return err == nil
}

func isWriteFenceExempt(method, reqPath string) bool {
	if reqPath == "/healthz" && (method == http.MethodGet || method == http.MethodHead) {
		return true
	}
	return reqPath == "/v0/local/identity" && method == http.MethodPost
}

// writeFenceMiddleware rejects all non-probe HTTP requests with 503 Service
// Unavailable + Retry-After while TEAMHUB_WRITE_FENCE_FILE exists on disk.
// When TEAMHUB_WRITE_FENCE_FILE is unset, it adds zero filesystem overhead.
func (a *App) writeFenceMiddleware() gin.HandlerFunc {
	fenceFile := strings.TrimSpace(a.cfg.WriteFenceFile)
	if fenceFile == "" {
		return func(c *gin.Context) {
			c.Next()
		}
	}
	return func(c *gin.Context) {
		if writeFenceActive(fenceFile) && !isWriteFenceExempt(c.Request.Method, c.Request.URL.Path) {
			c.Header("Retry-After", writeFenceRetryAfterSeconds)
			a.writeRetryableError(c, http.StatusServiceUnavailable, writeFenceErrorCode, writeFenceErrorMessage)
			c.Abort()
			return
		}
		c.Next()
	}
}

// waitForWriteFence polls until fenceFile is removed or ctx/workerCtx ends,
// then invokes start with default exponential backoff retries.
func waitForWriteFence(ctx, workerCtx context.Context, fenceFile string, pollInterval time.Duration, start func() error, onError func(error)) bool {
	return waitForWriteFenceWithRetry(ctx, workerCtx, fenceFile, pollInterval, writeFenceRetryPolicy{}, start, nil, func(_ int, err error) {
		if onError != nil {
			onError(err)
		}
	})
}

// waitForWriteFenceWithRetry polls until fenceFile is removed or ctx/workerCtx
// ends, then invokes start with bounded exponential backoff retries. It returns
// false only when canceled before reaching a terminal start outcome.
func waitForWriteFenceWithRetry(
	ctx, workerCtx context.Context,
	fenceFile string,
	pollInterval time.Duration,
	policy writeFenceRetryPolicy,
	start func() error,
	onRetry func(attempt, maxAttempts int, nextDelay time.Duration, err error),
	onFatal func(attempts int, err error),
) bool {
	if pollInterval <= 0 {
		pollInterval = defaultWriteFencePollPeriod
	}
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		if !writeFenceActive(fenceFile) {
			break
		}
		select {
		case <-ctx.Done():
			return false
		case <-workerCtx.Done():
			return false
		case <-ticker.C:
		}
	}
	policy = policy.normalized()
	delay := policy.initialDelay
	for attempt := 1; attempt <= policy.maxAttempts; attempt++ {
		if ctx.Err() != nil || workerCtx.Err() != nil {
			return false
		}
		err := start()
		if err == nil {
			return true
		}
		if ctx.Err() != nil || workerCtx.Err() != nil {
			return false
		}
		if attempt == policy.maxAttempts {
			if onFatal != nil {
				onFatal(attempt, err)
			}
			return true
		}
		if onRetry != nil {
			onRetry(attempt, policy.maxAttempts, delay, err)
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-workerCtx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
		delay = min(2*delay, policy.maxDelay)
	}
	return true
}
