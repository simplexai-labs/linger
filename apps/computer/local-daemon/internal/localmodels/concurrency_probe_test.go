package localmodels

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

func uint64Ptr(v uint64) *uint64 { return &v }

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type closeNotifyReadCloser struct {
	io.ReadCloser
	once    sync.Once
	onClose func()
}

func (c *closeNotifyReadCloser) Close() error {
	err := c.ReadCloser.Close()
	c.once.Do(c.onClose)
	return err
}

func TestBuildProbePromptSymmetryAndDistinctness(t *testing.T) {
	variants := []int{0, 1, 2, 3, 4, 5, 6}

	extractBodyTokens := func(t *testing.T, prompt string) []string {
		t.Helper()
		lines := strings.Split(prompt, "\n")
		if len(lines) != 3 {
			t.Fatalf("expected 3 lines in probe prompt, got %d", len(lines))
		}
		fields := strings.Fields(lines[1])
		if len(fields) < 3 || fields[0] != "Tokens:" || fields[len(fields)-1] != "." {
			t.Fatalf("unexpected body line framing: %q", lines[1])
		}
		return fields[1 : len(fields)-1]
	}

	for _, tc := range []struct {
		name      string
		wordCount int
		wantWords int
	}{
		{name: "default", wordCount: 0, wantWords: defaultProbePromptWords},
		{name: "default explicit", wordCount: defaultProbePromptWords, wantWords: defaultProbePromptWords},
		{name: "small 3", wordCount: 3, wantWords: 3},
		{name: "small 4", wordCount: 4, wantWords: 4},
		{name: "small 8", wordCount: 8, wantWords: 8},
		{name: "medium 64", wordCount: 64, wantWords: 64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prompts := make([]string, len(variants))
			bodies := make([][]string, len(variants))
			for i, v := range variants {
				prompts[i] = buildProbePrompt(v, tc.wordCount)
				bodies[i] = extractBodyTokens(t, prompts[i])
			}

			expectedSorted := make([]string, tc.wantWords)
			for i := range tc.wantWords {
				expectedSorted[i] = fmt.Sprintf("w%03d", i)
			}

			for i := range variants {
				if len(prompts[i]) != len(prompts[0]) {
					t.Fatalf("variant %d byte length = %d, want %d (baseline)", i, len(prompts[i]), len(prompts[0]))
				}
				if len(strings.Fields(prompts[i])) != len(strings.Fields(prompts[0])) {
					t.Fatalf("variant %d field count = %d, want %d", i, len(strings.Fields(prompts[i])), len(strings.Fields(prompts[0])))
				}
				if len(bodies[i]) != tc.wantWords {
					t.Fatalf("variant %d body token count = %d, want %d", i, len(bodies[i]), tc.wantWords)
				}
				sorted := slices.Clone(bodies[i])
				slices.Sort(sorted)
				if !slices.Equal(sorted, expectedSorted) {
					t.Fatalf("variant %d body token multiset does not match expected set", i)
				}
			}

			for i := 0; i < len(variants); i++ {
				for j := i + 1; j < len(variants); j++ {
					if prompts[i] == prompts[j] {
						t.Fatalf("variants %d and %d produced identical prompts", i, j)
					}
					if prompts[i][0] == prompts[j][0] {
						t.Fatalf("variants %d and %d share token-0 byte %q", i, j, prompts[i][0])
					}
					if tc.wantWords >= len(variants) && bodies[i][0] == bodies[j][0] {
						t.Fatalf("variants %d and %d share first body token %q", i, j, bodies[i][0])
					}
				}
			}

			if tc.wantWords >= 64 {
				for i := 0; i < len(variants); i++ {
					pairs := make(map[string]struct{}, tc.wantWords-1)
					for k := 0; k+1 < len(bodies[i]); k++ {
						pairs[bodies[i][k]+" "+bodies[i][k+1]] = struct{}{}
					}
					for j := i + 1; j < len(variants); j++ {
						for k := 0; k+1 < len(bodies[j]); k++ {
							pair := bodies[j][k] + " " + bodies[j][k+1]
							if _, overlap := pairs[pair]; overlap {
								t.Fatalf("variants %d and %d share adjacent body pair %q", i, j, pair)
							}
						}
					}
				}
			}
		})
	}
}

func TestConcurrencyProbePromotesParallelAndFallsBackWhenSerialized(t *testing.T) {
	t.Run("parallel requests promote to 2", func(t *testing.T) {
		clock := newTestClock(time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC))
		var mu sync.Mutex
		var sawModels atomic.Int32
		var completions atomic.Int32
		var prompts []string
		var maxInFlight atomic.Int32
		var inFlight atomic.Int32
		bothArrived := make(chan struct{})
		var closeBarrier sync.Once
		releaseBarrier := func() { closeBarrier.Do(func() { close(bothArrived) }) }
		clockAdvanced := make(chan struct{})
		var advanceOnce sync.Once

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" {
				t.Errorf("unexpected Authorization header: %q", r.Header.Get("Authorization"))
			}
			switch r.URL.Path {
			case "/v1/models":
				sawModels.Add(1)
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, `{"data":[]}`)
			case "/v1/chat/completions":
				cur := inFlight.Add(1)
				defer inFlight.Add(-1)
				for {
					prev := maxInFlight.Load()
					if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
						break
					}
				}
				body, _ := io.ReadAll(r.Body)
				var decoded probeChatRequest
				if err := json.Unmarshal(body, &decoded); err != nil {
					t.Errorf("invalid request JSON: %v", err)
				}
				if decoded.Stream || decoded.Temperature != 0 || decoded.MaxTokens != 32 || len(decoded.Messages) != 1 {
					t.Errorf("unexpected chat completions request: %+v", decoded)
				}
				mu.Lock()
				prompts = append(prompts, decoded.Messages[0].Content)
				mu.Unlock()
				n := completions.Add(1)
				if n == 1 {
					clock.Advance(40 * time.Millisecond)
				} else {
					if n == 3 {
						releaseBarrier()
					}
					select {
					case <-bothArrived:
					case <-r.Context().Done():
						return
					}
					advanceOnce.Do(func() {
						clock.Advance(40 * time.Millisecond)
						close(clockAdvanced)
					})
					<-clockAdvanced
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"OK"}}]}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()
		defer server.CloseClientConnections()
		defer releaseBarrier()

		prober := newConcurrencyProber("", "")
		prober.now = clock.Now
		prober.cfg.promptWords = 64
		prober.cfg.minOverheadMargin = 2 * time.Second
		prober.cfg.noiseAllowance = 20 * time.Millisecond

		detected, measured := prober.probe(context.Background(), testModel, server.URL+"/v1", 2)
		if detected != 2 || !measured {
			t.Fatalf("probe = (%d, %t), want (2, true)", detected, measured)
		}
		if sawModels.Load() == 0 {
			t.Fatal("expected /models readiness check")
		}
		if maxInFlight.Load() < 2 {
			t.Fatalf("maxInFlight = %d, want >= 2", maxInFlight.Load())
		}
		mu.Lock()
		defer mu.Unlock()
		if len(prompts) != 3 {
			t.Fatalf("len(prompts) = %d, want 3", len(prompts))
		}
		if prompts[0] == prompts[1] || prompts[0] == prompts[2] || prompts[1] == prompts[2] {
			t.Fatal("expected distinct prompts across baseline and Phase 2 calls")
		}
		if len(prompts[0]) != len(prompts[1]) || len(prompts[0]) != len(prompts[2]) {
			t.Fatalf("expected equal prompt lengths across baseline and Phase 2 calls, got %d, %d, %d",
				len(prompts[0]), len(prompts[1]), len(prompts[2]))
		}
		if prompts[0][0] == prompts[1][0] || prompts[0][0] == prompts[2][0] || prompts[1][0] == prompts[2][0] {
			t.Fatalf("expected distinct leading bytes across prompts, got %q, %q, %q",
				prompts[0][0], prompts[1][0], prompts[2][0])
		}
	})

	t.Run("serialized requests fall back to 1", func(t *testing.T) {
		clock := newTestClock(time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC))
		var serialize sync.Mutex
		var completions atomic.Int32
		bothArrived := make(chan struct{})
		var closeBarrier sync.Once
		releaseBarrier := func() { closeBarrier.Do(func() { close(bothArrived) }) }

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/models":
				w.WriteHeader(http.StatusOK)
			case "/v1/chat/completions":
				_, _ = io.Copy(io.Discard, r.Body)
				n := completions.Add(1)
				if n > 1 {
					if n == 3 {
						releaseBarrier()
					}
					select {
					case <-bothArrived:
					case <-r.Context().Done():
						return
					}
				}
				serialize.Lock()
				clock.Advance(60 * time.Millisecond)
				serialize.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"OK"}}]}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()
		defer server.CloseClientConnections()
		defer releaseBarrier()

		prober := newConcurrencyProber("", "")
		prober.now = clock.Now
		prober.cfg.promptWords = 32
		prober.cfg.noiseAllowance = 5 * time.Millisecond
		prober.cfg.minOverheadMargin = 2 * time.Second

		detected, measured := prober.probe(context.Background(), testModel, server.URL+"/v1", 2)
		if detected != 1 || !measured {
			t.Fatalf("probe = (%d, %t), want (1, true)", detected, measured)
		}
	})

	t.Run("slow second request hits deadline and cancels early", func(t *testing.T) {
		var completions atomic.Int32
		secondCanceled := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/models":
				w.WriteHeader(http.StatusOK)
			case "/v1/chat/completions":
				// Drain the JSON body so net/http enables background close detection on r.Context().
				_, _ = io.Copy(io.Discard, r.Body)
				n := completions.Add(1)
				if n <= 2 {
					time.Sleep(20 * time.Millisecond)
					_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"OK"}}]}`)
					return
				}
				select {
				case <-r.Context().Done():
					close(secondCanceled)
				case <-time.After(3 * time.Second):
					_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"OK"}}]}`)
				}
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()
		defer server.CloseClientConnections()

		prober := newConcurrencyProber("", "")
		prober.cfg.promptWords = 16
		prober.cfg.baselineTimeout = 2 * time.Second
		prober.cfg.minOverheadMargin = 40 * time.Millisecond
		prober.cfg.noiseAllowance = 5 * time.Millisecond

		started := time.Now()
		detected, measured := prober.probe(context.Background(), testModel, server.URL+"/v1", 2)
		elapsed := time.Since(started)
		if detected != 1 || !measured {
			t.Fatalf("probe = (%d, %t), want (1, true)", detected, measured)
		}
		if elapsed > time.Second {
			t.Fatalf("probe took %s, expected early cancellation", elapsed)
		}
		select {
		case <-secondCanceled:
		case <-time.After(time.Second):
			t.Fatal("expected slower Phase 2 HTTP request context to be canceled")
		}
	})

	t.Run("both slow concurrent requests hit deadline and fall back to 1", func(t *testing.T) {
		var completions atomic.Int32
		var canceled atomic.Int32
		bothCanceled := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/models":
				w.WriteHeader(http.StatusOK)
			case "/v1/chat/completions":
				_, _ = io.Copy(io.Discard, r.Body)
				if completions.Add(1) == 1 {
					time.Sleep(20 * time.Millisecond)
					_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"OK"}}]}`)
					return
				}
				select {
				case <-r.Context().Done():
					if canceled.Add(1) == 2 {
						close(bothCanceled)
					}
				case <-time.After(3 * time.Second):
					_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"OK"}}]}`)
				}
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()
		defer server.CloseClientConnections()

		prober := newConcurrencyProber("", "")
		prober.cfg.promptWords = 16
		prober.cfg.baselineTimeout = 2 * time.Second
		prober.cfg.minOverheadMargin = 40 * time.Millisecond
		prober.cfg.noiseAllowance = 5 * time.Millisecond

		started := time.Now()
		detected, measured := prober.probe(context.Background(), testModel, server.URL+"/v1", 2)
		elapsed := time.Since(started)
		if detected != 1 || !measured {
			t.Fatalf("probe = (%d, %t), want (1, true)", detected, measured)
		}
		if elapsed > time.Second {
			t.Fatalf("probe took %s, expected early cancellation", elapsed)
		}
		select {
		case <-bothCanceled:
		case <-time.After(time.Second):
			t.Fatalf("expected both Phase 2 HTTP request contexts to be canceled, got %d", canceled.Load())
		}
	})

	t.Run("phase 2 server error returns unmeasured", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			failOnFirst bool
		}{
			{name: "first parallel request fails", failOnFirst: true},
			{name: "second parallel request fails", failOnFirst: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var completions atomic.Int32
				firstDone := make(chan struct{})
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/v1/models":
						w.WriteHeader(http.StatusOK)
					case "/v1/chat/completions":
						_, _ = io.Copy(io.Discard, r.Body)
						n := completions.Add(1)
						if n == 1 {
							time.Sleep(20 * time.Millisecond)
							_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"OK"}}]}`)
							return
						}
						if tc.failOnFirst {
							if n == 2 {
								http.Error(w, "internal error", http.StatusInternalServerError)
								return
							}
							select {
							case <-r.Context().Done():
							case <-time.After(time.Second):
								_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"OK"}}]}`)
							}
							return
						}
						if n == 2 {
							w.Header().Set("Content-Type", "application/json")
							_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"OK"}}]}`)
							return
						}
						select {
						case <-firstDone:
							http.Error(w, "internal error", http.StatusInternalServerError)
						case <-r.Context().Done():
						}
					default:
						http.NotFound(w, r)
					}
				}))
				defer server.Close()
				defer server.CloseClientConnections()

				prober := newConcurrencyProber("", "")
				prober.cfg.promptWords = 16
				prober.cfg.baselineTimeout = 2 * time.Second
				prober.cfg.minOverheadMargin = 500 * time.Millisecond
				prober.cfg.noiseAllowance = 200 * time.Millisecond
				if !tc.failOnFirst {
					var chatResponses atomic.Int32
					baseTransport := prober.client.Transport
					prober.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
						resp, err := baseTransport.RoundTrip(req)
						if err != nil || req.URL.Path != "/v1/chat/completions" {
							return resp, err
						}
						if chatResponses.Add(1) == 2 {
							resp.Body = &closeNotifyReadCloser{
								ReadCloser: resp.Body,
								onClose:    func() { close(firstDone) },
							}
						}
						return resp, nil
					})
				}

				if detected, measured := prober.probe(context.Background(), testModel, server.URL+"/v1", 2); detected != 0 || measured {
					t.Fatalf("probe = (%d, %t), want (0, false)", detected, measured)
				}
				if !tc.failOnFirst {
					select {
					case <-firstDone:
					default:
						t.Fatal("expected first Phase 2 response body to close before second returned 500")
					}
				}
			})
		}
	})

	t.Run("2-way at 1.45x slowdown promotes to 2", func(t *testing.T) {
		clock := newTestClock(time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC))
		var completions atomic.Int32
		bothArrived := make(chan struct{})
		var closeBarrier sync.Once
		releaseBarrier := func() { closeBarrier.Do(func() { close(bothArrived) }) }
		clockAdvanced := make(chan struct{})
		var advanceOnce sync.Once

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/models":
				w.WriteHeader(http.StatusOK)
			case "/v1/chat/completions":
				_, _ = io.Copy(io.Discard, r.Body)
				n := completions.Add(1)
				if n == 1 {
					clock.Advance(100 * time.Millisecond)
				} else {
					if n == 3 {
						releaseBarrier()
					}
					select {
					case <-bothArrived:
					case <-r.Context().Done():
						return
					}
					advanceOnce.Do(func() {
						clock.Advance(145 * time.Millisecond)
						close(clockAdvanced)
					})
					<-clockAdvanced
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"OK"}}],"timings":{"predicted_n":8,"predicted_per_second":18.5}}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()
		defer server.CloseClientConnections()
		defer releaseBarrier()

		prober := newConcurrencyProber("", "")
		prober.now = clock.Now
		prober.cfg.promptWords = 32
		prober.cfg.noiseAllowance = 5 * time.Millisecond
		prober.cfg.minOverheadMargin = 2 * time.Second

		detected, measured := prober.probe(context.Background(), testModel, server.URL+"/v1", 2)
		if detected != 2 || !measured {
			t.Fatalf("probe at 1.45x = (%d, %t), want (2, true)", detected, measured)
		}
	})

	t.Run("4-way batched model with readable decode speed promotes to 4", func(t *testing.T) {
		clock := newTestClock(time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC))
		var mu sync.Mutex
		var prompts []string
		var completions atomic.Int32
		var inFlight atomic.Int32
		var maxInFlight atomic.Int32
		wave2Ready := make(chan struct{})
		wave4Ready := make(chan struct{})
		wave2Done := make(chan struct{})
		wave4Done := make(chan struct{})
		var closeW2, closeW4, advW2, advW4 sync.Once
		releaseAll := func() {
			closeW2.Do(func() { close(wave2Ready) })
			closeW4.Do(func() { close(wave4Ready) })
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/models":
				w.WriteHeader(http.StatusOK)
			case "/v1/chat/completions":
				cur := inFlight.Add(1)
				defer inFlight.Add(-1)
				for {
					prev := maxInFlight.Load()
					if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
						break
					}
				}
				body, _ := io.ReadAll(r.Body)
				var decoded probeChatRequest
				if err := json.Unmarshal(body, &decoded); err != nil {
					t.Errorf("invalid request JSON: %v", err)
				}
				mu.Lock()
				prompts = append(prompts, decoded.Messages[0].Content)
				mu.Unlock()

				n := completions.Add(1)
				var tps float64
				switch {
				case n == 1:
					clock.Advance(100 * time.Millisecond)
					tps = 26.0
				case n <= 3:
					if n == 3 {
						closeW2.Do(func() { close(wave2Ready) })
					}
					select {
					case <-wave2Ready:
					case <-r.Context().Done():
						return
					}
					advW2.Do(func() {
						clock.Advance(140 * time.Millisecond)
						close(wave2Done)
					})
					<-wave2Done
					tps = 18.0
				default:
					if n == 7 {
						closeW4.Do(func() { close(wave4Ready) })
					}
					select {
					case <-wave4Ready:
					case <-r.Context().Done():
						return
					}
					advW4.Do(func() {
						clock.Advance(220 * time.Millisecond)
						close(wave4Done)
					})
					<-wave4Done
					tps = 14.0
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"content":"OK"}}],"timings":{"predicted_n":8,"predicted_per_second":%.1f}}`, tps)
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()
		defer server.CloseClientConnections()
		defer releaseAll()

		prober := newConcurrencyProber("", "")
		prober.now = clock.Now
		prober.cfg.promptWords = 64
		prober.cfg.noiseAllowance = 5 * time.Millisecond
		prober.cfg.minOverheadMargin = 2 * time.Second

		detected, measured := prober.probe(context.Background(), testModel, server.URL+"/v1", 4)
		if detected != 4 || !measured {
			t.Fatalf("4-way probe = (%d, %t), want (4, true)", detected, measured)
		}
		if maxInFlight.Load() < 4 {
			t.Fatalf("maxInFlight = %d, want >= 4", maxInFlight.Load())
		}
		mu.Lock()
		defer mu.Unlock()
		if len(prompts) != 7 {
			t.Fatalf("len(prompts) = %d, want 7 (1 baseline + 2-way + 4-way)", len(prompts))
		}
		seenTags := make(map[byte]struct{}, len(prompts))
		for i, p := range prompts {
			if len(p) != len(prompts[0]) {
				t.Fatalf("prompt %d byte len = %d, want %d", i, len(p), len(prompts[0]))
			}
			if _, dup := seenTags[p[0]]; dup {
				t.Fatalf("prompt %d shares leading token byte %q across waves", i, p[0])
			}
			seenTags[p[0]] = struct{}{}
		}
	})

	t.Run("4-way falls back cleanly to 2 when wave 4 drops below readable speed or exceeds slowdown", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			wave4Delay time.Duration
			wave4TPS   float64
			wave4PredN int
			wantDetect uint64
		}{
			{
				name:       "unreadable decode speed at k=4 lands at 2",
				wave4Delay: 220 * time.Millisecond,
				wave4TPS:   8.5,
				wave4PredN: 8,
				wantDetect: 2,
			},
			{
				name:       "excess slowdown at k=4 lands at 2",
				wave4Delay: 300 * time.Millisecond,
				wave4TPS:   14.0,
				wave4PredN: 8,
				wantDetect: 2,
			},
			{
				name:       "short predicted_n (< 4) ignores noisy timings and allows k=4",
				wave4Delay: 220 * time.Millisecond,
				wave4TPS:   5.0,
				wave4PredN: 3,
				wantDetect: 4,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				clock := newTestClock(time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC))
				var completions atomic.Int32
				wave2Ready := make(chan struct{})
				wave4Ready := make(chan struct{})
				wave2Done := make(chan struct{})
				wave4Done := make(chan struct{})
				var closeW2, closeW4, advW2, advW4 sync.Once
				releaseAll := func() {
					closeW2.Do(func() { close(wave2Ready) })
					closeW4.Do(func() { close(wave4Ready) })
				}

				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/v1/models":
						w.WriteHeader(http.StatusOK)
					case "/v1/chat/completions":
						_, _ = io.Copy(io.Discard, r.Body)
						n := completions.Add(1)
						switch {
						case n == 1:
							clock.Advance(100 * time.Millisecond)
							_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"OK"}}],"timings":{"predicted_n":8,"predicted_per_second":25.0}}`)
						case n <= 3:
							if n == 3 {
								closeW2.Do(func() { close(wave2Ready) })
							}
							select {
							case <-wave2Ready:
							case <-r.Context().Done():
								return
							}
							advW2.Do(func() {
								clock.Advance(140 * time.Millisecond)
								close(wave2Done)
							})
							<-wave2Done
							_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"OK"}}],"timings":{"predicted_n":8,"predicted_per_second":18.0}}`)
						default:
							if n == 7 {
								closeW4.Do(func() { close(wave4Ready) })
							}
							select {
							case <-wave4Ready:
							case <-r.Context().Done():
								return
							}
							advW4.Do(func() {
								clock.Advance(tc.wave4Delay)
								close(wave4Done)
							})
							<-wave4Done
							_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"content":"OK"}}],"timings":{"predicted_n":%d,"predicted_per_second":%.1f}}`, tc.wave4PredN, tc.wave4TPS)
						}
					default:
						http.NotFound(w, r)
					}
				}))
				defer server.Close()
				defer server.CloseClientConnections()
				defer releaseAll()

				prober := newConcurrencyProber("", "")
				prober.now = clock.Now
				prober.cfg.promptWords = 32
				prober.cfg.noiseAllowance = 5 * time.Millisecond
				prober.cfg.minOverheadMargin = 2 * time.Second

				detected, measured := prober.probe(context.Background(), testModel, server.URL+"/v1", 4)
				if detected != tc.wantDetect || !measured {
					t.Fatalf("probe = (%d, %t), want (%d, true)", detected, measured, tc.wantDetect)
				}
			})
		}
	})

	t.Run("2-slot FIFO server is rejected back to 2 for configured 4 and 3", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			configured  uint64
			queuedExtra time.Duration
		}{
			{name: "configured 4 queues 2 behind 2 slots (110ms = 2.2x t1)", configured: 4, queuedExtra: 55 * time.Millisecond},
			{name: "configured 3 queues 1 behind 2 slots (105ms = 2.1x t1)", configured: 3, queuedExtra: 50 * time.Millisecond},
		} {
			t.Run(tc.name, func(t *testing.T) {
				clock := newTestClock(time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC))
				var completions atomic.Int32
				wave2Ready := make(chan struct{})
				wave2Done := make(chan struct{})
				waveNextReady := make(chan struct{})
				batch1Done := make(chan struct{})
				batch2Done := make(chan struct{})
				var closeW2, advW2, closeNext, advB1, advB2 sync.Once
				releaseAll := func() {
					closeW2.Do(func() { close(wave2Ready) })
					closeNext.Do(func() { close(waveNextReady) })
					advB1.Do(func() { close(batch1Done) })
					advB2.Do(func() { close(batch2Done) })
				}
				totalExpected := int32(1 + 2 + tc.configured)

				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/v1/models":
						w.WriteHeader(http.StatusOK)
					case "/v1/chat/completions":
						_, _ = io.Copy(io.Discard, r.Body)
						n := completions.Add(1)
						switch {
						case n == 1:
							clock.Advance(50 * time.Millisecond)
						case n <= 3:
							if n == 3 {
								closeW2.Do(func() { close(wave2Ready) })
							}
							select {
							case <-wave2Ready:
							case <-r.Context().Done():
								return
							}
							advW2.Do(func() {
								clock.Advance(55 * time.Millisecond)
								close(wave2Done)
							})
							<-wave2Done
						case n <= 5:
							if n == totalExpected {
								closeNext.Do(func() { close(waveNextReady) })
							}
							select {
							case <-waveNextReady:
							case <-r.Context().Done():
								return
							}
							advB1.Do(func() {
								clock.Advance(55 * time.Millisecond)
								close(batch1Done)
							})
							<-batch1Done
						default:
							if n == totalExpected {
								closeNext.Do(func() { close(waveNextReady) })
							}
							select {
							case <-waveNextReady:
							case <-r.Context().Done():
								return
							}
							select {
							case <-batch1Done:
							case <-r.Context().Done():
								return
							}
							advB2.Do(func() {
								clock.Advance(tc.queuedExtra)
								close(batch2Done)
							})
							<-batch2Done
						}
						w.Header().Set("Content-Type", "application/json")
						_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"OK"}}],"timings":{"predicted_n":8,"predicted_per_second":22.0}}`)
					default:
						http.NotFound(w, r)
					}
				}))
				defer server.Close()
				defer server.CloseClientConnections()
				defer releaseAll()

				prober := newConcurrencyProber("", "")
				prober.now = clock.Now
				prober.cfg.promptWords = 32
				prober.cfg.noiseAllowance = 5 * time.Millisecond
				prober.cfg.minOverheadMargin = 2 * time.Second

				detected, measured := prober.probe(context.Background(), testModel, server.URL+"/v1", tc.configured)
				if detected != 2 || !measured {
					t.Fatalf("2-slot FIFO probe (configured=%d) = (%d, %t), want (2, true)", tc.configured, detected, measured)
				}
			})
		}
	})

	t.Run("wave 2 deadline is not clamped to single-request baselineTimeout", func(t *testing.T) {
		cfg := defaultProbeConfig()
		t1 := 12 * time.Second
		t2 := 17500 * time.Millisecond
		eff := cfg.effectiveThresholdFor(t1, t2, 4)
		deadline := cfg.attemptDeadlineForThreshold(t1, eff, 4)
		if eff <= cfg.baselineTimeout {
			t.Fatalf("expected effectiveThreshold (%s) > baselineTimeout (%s) for slow 12s model", eff, cfg.baselineTimeout)
		}
		if deadline <= eff || deadline > 2*cfg.baselineTimeout {
			t.Fatalf("wave 2 deadline = %s, want strictly > effectiveThreshold (%s) and <= %s", deadline, eff, 2*cfg.baselineTimeout)
		}

		// End-to-end scaled clock: baselineTimeout=100ms, t1=40ms, t2=55ms ->
		// effectiveThreshold=100.65ms > baselineTimeout, deadline=110.65ms <= 200ms.
		// Hanging Wave 2 requests must definitively reject to 2 (not unmeasured).
		clock := newTestClock(time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC))
		var completions atomic.Int32
		wave2Ready := make(chan struct{})
		wave2Done := make(chan struct{})
		var closeW2, advW2 sync.Once
		releaseAll := func() { closeW2.Do(func() { close(wave2Ready) }) }

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/models":
				w.WriteHeader(http.StatusOK)
			case "/v1/chat/completions":
				_, _ = io.Copy(io.Discard, r.Body)
				n := completions.Add(1)
				switch {
				case n == 1:
					clock.Advance(40 * time.Millisecond)
					_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"OK"}}]}`)
				case n <= 3:
					if n == 3 {
						closeW2.Do(func() { close(wave2Ready) })
					}
					select {
					case <-wave2Ready:
					case <-r.Context().Done():
						return
					}
					advW2.Do(func() {
						clock.Advance(55 * time.Millisecond)
						close(wave2Done)
					})
					<-wave2Done
					_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"OK"}}]}`)
				default:
					select {
					case <-r.Context().Done():
					case <-time.After(3 * time.Second):
						_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"OK"}}]}`)
					}
				}
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()
		defer server.CloseClientConnections()
		defer releaseAll()

		prober := newConcurrencyProber("", "")
		prober.now = clock.Now
		prober.cfg.promptWords = 16
		prober.cfg.baselineTimeout = 100 * time.Millisecond
		prober.cfg.noiseAllowance = 5 * time.Millisecond
		prober.cfg.minOverheadMargin = 10 * time.Millisecond

		detected, measured := prober.probe(context.Background(), testModel, server.URL+"/v1", 4)
		if detected != 2 || !measured {
			t.Fatalf("wave 2 timeout above baselineTimeout = (%d, %t), want (2, true)", detected, measured)
		}
	})

	t.Run("slow HTTP 200 followed by sibling HTTP 500 returns unmeasured", func(t *testing.T) {
		clock := newTestClock(time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC))
		var chatCalls atomic.Int32
		prober := newConcurrencyProber("", "")
		prober.now = clock.Now
		prober.cfg.promptWords = 16
		prober.cfg.noiseAllowance = 5 * time.Millisecond
		prober.cfg.minOverheadMargin = 2 * time.Second
		prober.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/v1/models" {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"data":[]}`)),
					Header:     make(http.Header),
				}, nil
			}
			n := chatCalls.Add(1)
			switch n {
			case 1:
				clock.Advance(40 * time.Millisecond)
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"OK"}}]}`)),
					Header:     make(http.Header),
				}, nil
			case 2:
				// Request A finishes first with slow HTTP 200 (> threshold 69ms),
				// causing probeWave to set definitiveReject=true and cancel attemptCtx.
				clock.Advance(120 * time.Millisecond)
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"OK"}}]}`)),
					Header:     make(http.Header),
				}, nil
			default:
				// Wait until probeWave processed Request A and canceled attemptCtx,
				// then surface an HTTP 500 response from the server.
				<-req.Context().Done()
				return &http.Response{
					StatusCode: http.StatusInternalServerError,
					Body:       io.NopCloser(strings.NewReader("server failure")),
					Header:     make(http.Header),
				}, nil
			}
		})

		detected, measured := prober.probe(context.Background(), testModel, "http://127.0.0.1:18080/v1", 2)
		if detected != 0 || measured {
			t.Fatalf("slow 200 + sibling 500 = (%d, %t), want (0, false)", detected, measured)
		}
	})
}

func TestConcurrencyProbeDeployAuthAndFallbacks(t *testing.T) {
	writeRecord := func(t *testing.T, stateDir, fileName, recordID, deployDir, endpointModel, baseURL, token string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(stateDir, "library", "models"), 0o700); err != nil {
			t.Fatal(err)
		}
		if deployDir != "" {
			if err := os.MkdirAll(deployDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if token != "" {
				if err := os.WriteFile(filepath.Join(deployDir, "api-key"), []byte(token+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
		doc := map[string]any{
			"id": recordID,
			"plan": map[string]any{
				"endpoint": map[string]any{
					"base_url": baseURL,
					"model":    endpointModel,
				},
				"service": map[string]any{
					"deploy_dir": deployDir,
				},
			},
		}
		encoded, _ := json.Marshal(doc)
		if err := os.WriteFile(filepath.Join(stateDir, "library", "models", fileName), encoded, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("attaches deploy api-key and endpoint model across record match modes", func(t *testing.T) {
		const secret = "probe-bearer-secret"
		const endpointModel = "served-qwen3-4b"
		var sawModelsAuth atomic.Bool
		var sawChatModel string
		var mu sync.Mutex

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+secret {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			switch r.URL.Path {
			case "/v1/models":
				sawModelsAuth.Store(true)
				w.WriteHeader(http.StatusOK)
			case "/v1/chat/completions":
				body, _ := io.ReadAll(r.Body)
				var decoded probeChatRequest
				_ = json.Unmarshal(body, &decoded)
				mu.Lock()
				sawChatModel = decoded.Model
				mu.Unlock()
				time.Sleep(15 * time.Millisecond)
				_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"OK"}}]}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		for _, tc := range []struct {
			name     string
			fileName string
			recordID string
			baseURL  string
		}{
			{name: "exact id", fileName: "other.json", recordID: testModel, baseURL: "http://127.0.0.1:1/v1"},
			{name: "sanitized id", fileName: sanitizeModelFilename(testModel) + ".json", recordID: "", baseURL: "http://127.0.0.1:1/v1"},
			{name: "base_url fallback", fileName: "by-url.json", recordID: "unrelated-id", baseURL: strings.ToUpper(server.URL) + "/v1/"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				stateDir := t.TempDir()
				deployDir := filepath.Join(t.TempDir(), "deploy")
				writeRecord(t, stateDir, tc.fileName, tc.recordID, deployDir, endpointModel, tc.baseURL, secret)

				prober := newConcurrencyProber("", stateDir)
				prober.cfg.promptWords = 16
				prober.cfg.noiseAllowance = 500 * time.Millisecond
				detected, measured := prober.probe(context.Background(), testModel, server.URL+"/v1", 2)
				if detected != 2 || !measured {
					t.Fatalf("probe = (%d, %t), want (2, true)", detected, measured)
				}
				if !sawModelsAuth.Load() {
					t.Fatal("expected /models GET to receive Bearer token")
				}
				mu.Lock()
				gotModel := sawChatModel
				mu.Unlock()
				if gotModel != endpointModel {
					t.Fatalf("request model = %q, want %q", gotModel, endpointModel)
				}
			})
		}
	})

	t.Run("unauthorized readiness returns unmeasured immediately", func(t *testing.T) {
		var attempts atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}))
		defer server.Close()

		prober := newConcurrencyProber("", "")
		prober.cfg.readinessTimeout = 5 * time.Second
		detected, measured := prober.probe(context.Background(), testModel, server.URL+"/v1", 2)
		if detected != 0 || measured {
			t.Fatalf("probe = (%d, %t), want (0, false)", detected, measured)
		}
		if attempts.Load() != 1 {
			t.Fatalf("401 readiness attempts = %d, want 1", attempts.Load())
		}
	})

	t.Run("non-2xx invalid JSON empty choices and non-loopback return unmeasured", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			body string
			code int
		}{
			{name: "server 500", code: http.StatusInternalServerError, body: `error`},
			{name: "invalid json", code: http.StatusOK, body: `not-json`},
			{name: "empty choices", code: http.StatusOK, body: `{"choices":[]}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/v1/models" {
						w.WriteHeader(http.StatusOK)
						return
					}
					w.WriteHeader(tc.code)
					_, _ = io.WriteString(w, tc.body)
				}))
				defer server.Close()

				prober := newConcurrencyProber("", "")
				prober.cfg.promptWords = 8
				if detected, measured := prober.probe(context.Background(), testModel, server.URL+"/v1", 2); detected != 0 || measured {
					t.Fatalf("probe = (%d, %t), want (0, false)", detected, measured)
				}
			})
		}

		prober := newConcurrencyProber("", "")
		if detected, measured := prober.probe(context.Background(), testModel, "https://example.com/v1", 2); detected != 0 || measured {
			t.Fatalf("non-loopback probe = (%d, %t), want (0, false)", detected, measured)
		}
		if detected, measured := prober.probe(context.Background(), testModel, "http://127.0.0.1:1/v1", 1); detected != 1 || measured {
			t.Fatalf("configured=1 probe = (%d, %t), want (1, false)", detected, measured)
		}
	})
}

func TestProbeCachePersistenceAndInvalidation(t *testing.T) {
	dir := t.TempDir()
	base := probeFingerprintFor("0.9.0", wire.LocalModel{
		ID:            testModel,
		Engine:        "llamacpp",
		EngineLabel:   "llama.cpp b11370",
		Pool:          "gpu:0",
		ContextTokens: 32768,
		Concurrency:   uint64Ptr(4),
	})
	if base.ProbeVersion != concurrencyProbeVersion {
		t.Fatalf("base.ProbeVersion = %d, want %d", base.ProbeVersion, concurrencyProbeVersion)
	}

	cache := newProbeCache(dir)
	cache.put(base, 4, time.Unix(1700000000, 0).UTC())

	reloaded := newProbeCache(dir)
	if detected, ok := reloaded.get(base); !ok || detected != 4 {
		t.Fatalf("reloaded.get(base) = (%d, %t), want (4, true)", detected, ok)
	}
	overCap := base
	overCap.ConfiguredConcurrency = 8
	reloaded.put(overCap, maxProbedConcurrency+1, time.Unix(1700000001, 0).UTC())
	if detected, ok := reloaded.get(overCap); ok {
		t.Fatalf("reloaded.get(overCap) = (%d, true), want miss above maxProbedConcurrency", detected)
	}
	reloaded.put(base, 4, time.Unix(1700000002, 0).UTC())

	mutations := []probeFingerprint{
		func() probeFingerprint { f := base; f.Engine = "polystrata"; return f }(),
		func() probeFingerprint { f := base; f.EngineLabel = "llama.cpp b11400"; return f }(),
		func() probeFingerprint { f := base; f.Pool = "system"; return f }(),
		func() probeFingerprint { f := base; f.ContextTokens = 65536; return f }(),
		func() probeFingerprint { f := base; f.ConfiguredConcurrency = 2; return f }(),
		func() probeFingerprint { f := base; f.ToolVersion = "0.9.1"; return f }(),
		func() probeFingerprint { f := base; f.ProbeVersion = 0; return f }(),
		func() probeFingerprint { f := base; f.ProbeVersion = concurrencyProbeVersion - 1; return f }(),
	}
	for i, mutated := range mutations {
		if detected, ok := reloaded.get(mutated); ok {
			t.Fatalf("mutation %d unexpectedly hit cache with detected=%d", i, detected)
		}
	}

	// Stale v2 cache entries (probe_version=2) and legacy unversioned entries
	// miss cleanly under v3 so models re-probe without invalidating the schema.
	for _, tc := range []struct {
		name         string
		versionField string
		legacyVer    uint64
	}{
		{name: "legacy unversioned v1", versionField: "", legacyVer: 0},
		{name: "stale v2", versionField: `,"probe_version":2`, legacyVer: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			legacyDir := t.TempDir()
			legacyJSON := `{"schema":"` + concurrencyProbeSchema + `","entries":{"` + testModel + `":{"fingerprint":{"model_id":"` + testModel + `","engine":"llamacpp","engine_label":"llama.cpp b11370","pool":"gpu:0","context_tokens":32768,"configured_concurrency":4,"tool_version":"0.9.0"` + tc.versionField + `},"detected":1,"probed_at":"2026-11-24T00:00:00Z"}}}`
			if err := os.WriteFile(filepath.Join(legacyDir, concurrencyProbeFileName), []byte(legacyJSON), 0o600); err != nil {
				t.Fatal(err)
			}
			legacyCache := newProbeCache(legacyDir)
			if detected, ok := legacyCache.get(base); ok {
				t.Fatalf("legacyCache.get(base) = (%d, true), want miss for %s entry", detected, tc.name)
			}
			legacyFP := base
			legacyFP.ProbeVersion = tc.legacyVer
			if detected, ok := legacyCache.get(legacyFP); !ok || detected != 1 {
				t.Fatalf("legacyCache.get(legacyFP) = (%d, %t), want (1, true)", detected, ok)
			}
			legacyCache.put(base, 4, time.Unix(1700000100, 0).UTC())
			upgraded := newProbeCache(legacyDir)
			if detected, ok := upgraded.get(base); !ok || detected != 4 {
				t.Fatalf("upgraded.get(base) = (%d, %t), want (4, true)", detected, ok)
			}
		})
	}
}

func newProbeTestLibrary(t *testing.T, fake *fakeTool, cacheDir string, record *recorder) *Library {
	t.Helper()
	library := New(Options{
		Tool:                &fake.tool,
		Environment:         map[string]string{"LOCALMODELS_FAKE_TOOL": "1", "PATH": os.Getenv("PATH")},
		JobDirectory:        filepath.Join(t.TempDir(), "jobs"),
		ProbeCacheDirectory: cacheDir,
		Publish:             record.publish,
		RuntimeChanged:      record.runtimeChanged,
		ProgressInterval:    20 * time.Millisecond,
		EnsureLoadTimeout:   20 * time.Second,
	})
	library.prober.cfg.promptWords = 16
	library.prober.cfg.noiseAllowance = 500 * time.Millisecond
	t.Cleanup(library.Close)
	return library
}

func loadedModelWithConcurrency(baseURL, engine string, concurrency any) map[string]any {
	row := model(testModel, "loaded")
	row["engine"] = engine
	row["engine_label"] = "llama.cpp b11370"
	if concurrency != nil {
		row["concurrency"] = concurrency
	}
	row["endpoint"] = map[string]any{
		"base_url":      baseURL + "/v1",
		"gateway_model": "localmodels-library/" + testModel,
	}
	return row
}

func TestLibraryProbeLifecycleOverlayEnsureLoadedAndCacheReuse(t *testing.T) {
	gate := make(chan struct{})
	var closeGate sync.Once
	releaseGate := func() { closeGate.Do(func() { close(gate) }) }
	probeEntered := make(chan struct{}, 1)
	var httpCalls atomic.Int32
	const secret = "live-slot-secret"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpCalls.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+secret {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/models":
			w.WriteHeader(http.StatusOK)
		case "/v1/chat/completions":
			select {
			case probeEntered <- struct{}{}:
			default:
			}
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
			time.Sleep(15 * time.Millisecond)
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"OK"}}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	defer releaseGate()

	fake := newFakeTool(t)
	deployDir := filepath.Join(t.TempDir(), "deploy")
	if err := os.MkdirAll(deployDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deployDir, "api-key"), []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(fake.state, "library", "models"), 0o700); err != nil {
		t.Fatal(err)
	}
	deployJSON, _ := json.Marshal(map[string]any{
		"id": testModel,
		"plan": map[string]any{
			"endpoint": map[string]any{"base_url": server.URL + "/v1", "model": "deployed-qwen"},
			"service":  map[string]any{"deploy_dir": deployDir},
		},
	})
	if err := os.WriteFile(filepath.Join(fake.state, "library", "models", sanitizeModelFilename(testModel)+".json"), deployJSON, 0o600); err != nil {
		t.Fatal(err)
	}

	fake.write("status.json", status(loadedModelWithConcurrency(server.URL, "llamacpp", 4)))
	cacheDir := t.TempDir()
	record := &recorder{}
	library := newProbeTestLibrary(t, fake, cacheDir, record)
	library.progressInterval = time.Hour // keep reconcile out of the way

	// First read sees loaded(concurrency=4) and overlays concurrency_probing=true
	// while the one-time probe waits on gate.
	first := library.Refresh(context.Background())
	probingRow := modelState(first, testModel)
	if probingRow == nil || probingRow.State != "loading" ||
		probingRow.ConcurrencyProbing == nil || !*probingRow.ConcurrencyProbing ||
		probingRow.Endpoint != nil || probingRow.Concurrency != nil {
		t.Fatalf("first probing snapshot row = %+v", probingRow)
	}
	if record.changes() != 0 {
		t.Fatalf("runtimeChanged before probe completed = %d, want 0", record.changes())
	}
	library.mu.Lock()
	adopted := library.hasAdoptedJobLocked(first)
	library.mu.Unlock()
	if adopted {
		t.Fatal("expected probing model not to be treated as an adopted job")
	}

	// EnsureLoaded waits while concurrency probe is in flight.
	ensureDone := make(chan error, 1)
	go func() {
		ensureDone <- library.EnsureLoaded(context.Background(), testPiModel)
	}()

	<-probeEntered
	select {
	case err := <-ensureDone:
		t.Fatalf("EnsureLoaded returned %v while probing was still running", err)
	case <-time.After(60 * time.Millisecond):
	}

	releaseGate()
	if err := <-ensureDone; err != nil {
		t.Fatalf("EnsureLoaded returned %v", err)
	}

	waitFor(t, "loaded snapshot with detected concurrency", func() bool {
		m := modelState(record.last(), testModel)
		return m != nil && m.State == "loaded" && m.ConcurrencyProbing == nil && m.Concurrency != nil && *m.Concurrency == 4
	})
	waitFor(t, "runtimeChanged after probe published loaded model", func() bool {
		return record.changes() > 0
	})

	// A new Library sharing concurrency-probes.json uses cached result with 0 HTTP probes.
	callsBeforeRestart := httpCalls.Load()
	restartedRecord := &recorder{}
	restarted := newProbeTestLibrary(t, fake, cacheDir, restartedRecord)
	restarted.progressInterval = time.Hour
	cachedSnapshot := restarted.Refresh(context.Background())
	cachedRow := modelState(cachedSnapshot, testModel)
	if cachedRow == nil || cachedRow.State != "loaded" || cachedRow.ConcurrencyProbing != nil ||
		cachedRow.Concurrency == nil || *cachedRow.Concurrency != 4 {
		t.Fatalf("restarted cached row = %+v", cachedRow)
	}
	if httpCalls.Load() != callsBeforeRestart {
		t.Fatalf("expected 0 HTTP calls on cache hit, got %d new calls", httpCalls.Load()-callsBeforeRestart)
	}
}

func TestLibraryProbeSkipsLowOrUnsetConcurrencyAndCancelsOnUnload(t *testing.T) {
	t.Run("configured <= 1 and nil skip HTTP probing", func(t *testing.T) {
		var httpCalls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpCalls.Add(1)
			http.NotFound(w, r)
		}))
		defer server.Close()

		for _, tc := range []struct {
			name        string
			concurrency any
			slots       int
			want        *uint64
		}{
			{name: "configured 1", concurrency: 1, want: uint64Ptr(1)},
			{name: "unset concurrency", concurrency: nil, want: nil},
			{name: "one effective slot", concurrency: 4, slots: 1, want: uint64Ptr(1)},
			{name: "one effective slot with unset concurrency", concurrency: nil, slots: 1, want: uint64Ptr(1)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fake := newFakeTool(t)
				loaded := loadedModelWithConcurrency(server.URL, "llamacpp", tc.concurrency)
				if tc.slots > 0 {
					loaded["effective_posture"] = map[string]any{
						"context_tokens": 16384, "slots": tc.slots, "kv_cache_quant": "q8_0",
					}
				}
				fake.write("status.json", status(loaded))
				record := &recorder{}
				library := newProbeTestLibrary(t, fake, t.TempDir(), record)
				library.progressInterval = time.Hour
				snap := library.Refresh(context.Background())
				row := modelState(snap, testModel)
				if row == nil || row.State != "loaded" || row.ConcurrencyProbing != nil {
					t.Fatalf("row = %+v", row)
				}
				if (row.Concurrency == nil) != (tc.want == nil) || (tc.want != nil && *row.Concurrency != *tc.want) {
					t.Fatalf("Concurrency = %v, want %v", row.Concurrency, tc.want)
				}
				if httpCalls.Load() != 0 {
					t.Fatalf("httpCalls = %d, want 0", httpCalls.Load())
				}
			})
		}
	})

	t.Run("unload cancels active concurrency probe", func(t *testing.T) {
		probeCanceled := make(chan struct{})
		var cancelOnce sync.Once
		probeStarted := make(chan struct{}, 1)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/models" {
				w.WriteHeader(http.StatusOK)
				return
			}
			// Drain the JSON body so net/http enables background close detection on r.Context().
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case probeStarted <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
				cancelOnce.Do(func() { close(probeCanceled) })
			case <-time.After(5 * time.Second):
			}
		}))
		defer server.Close()
		defer server.CloseClientConnections()

		fake := newFakeTool(t)
		fake.write("status.json", status(loadedModelWithConcurrency(server.URL, "llamacpp", 2)))
		idleStatus, _ := json.Marshal(status(model(testModel, "idle")))
		fake.script("unload", fakeScript{
			Lines:       []fakeLine{{Line: resultLine(testModel)}},
			StatusAfter: idleStatus,
		})
		record := &recorder{}
		library := newProbeTestLibrary(t, fake, t.TempDir(), record)
		library.progressInterval = time.Hour

		snap := library.Refresh(context.Background())
		if row := modelState(snap, testModel); row == nil || row.ConcurrencyProbing == nil || !*row.ConcurrencyProbing {
			t.Fatalf("expected concurrency_probing=true, got %+v", row)
		}
		<-probeStarted

		refusal, answered := library.Act(context.Background(), Action{Name: ActionUnload, Model: testModel}, soon())
		if !answered || refusal != nil {
			t.Fatalf("unload answered=%t refusal=%+v", answered, refusal)
		}
		select {
		case <-probeCanceled:
		case <-time.After(2 * time.Second):
			t.Fatal("expected unload to cancel active concurrency probe")
		}
		waitFor(t, "idle snapshot after unload", func() bool {
			row := modelState(record.last(), testModel)
			return row != nil && row.State == "idle" && row.ConcurrencyProbing == nil
		})
	})

	t.Run("reload with one effective slot cancels active concurrency probe", func(t *testing.T) {
		probeCanceled := make(chan struct{})
		var cancelOnce sync.Once
		probeStarted := make(chan struct{}, 1)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/models" {
				w.WriteHeader(http.StatusOK)
				return
			}
			// Drain the JSON body so net/http enables background close detection on r.Context().
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case probeStarted <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
				cancelOnce.Do(func() { close(probeCanceled) })
			case <-time.After(5 * time.Second):
			}
		}))
		defer server.Close()
		defer server.CloseClientConnections()

		loadedWithSlots := func(slots int) map[string]any {
			loaded := loadedModelWithConcurrency(server.URL, "llamacpp", 4)
			loaded["effective_posture"] = map[string]any{
				"context_tokens": 16384, "slots": slots, "kv_cache_quant": "q8_0",
			}
			return loaded
		}
		fake := newFakeTool(t)
		fake.write("status.json", status(loadedWithSlots(4)))
		library := newProbeTestLibrary(t, fake, t.TempDir(), &recorder{})
		library.progressInterval = time.Hour

		snap := library.Refresh(context.Background())
		if row := modelState(snap, testModel); row == nil || row.ConcurrencyProbing == nil || !*row.ConcurrencyProbing {
			t.Fatalf("expected concurrency_probing=true, got %+v", row)
		}
		<-probeStarted

		fake.write("status.json", status(loadedWithSlots(1)))
		snap = library.Refresh(context.Background())
		row := modelState(snap, testModel)
		if row == nil || row.State != "loaded" || row.ConcurrencyProbing != nil ||
			row.Concurrency == nil || *row.Concurrency != 1 {
			t.Fatalf("one-slot row = %+v", row)
		}
		select {
		case <-probeCanceled:
		case <-time.After(2 * time.Second):
			t.Fatal("expected the one-slot reload to cancel the active concurrency probe")
		}
	})

	t.Run("ensureLoaded waits through post-load concurrency probe", func(t *testing.T) {
		gate := make(chan struct{})
		var closeGate sync.Once
		releaseGate := func() { closeGate.Do(func() { close(gate) }) }
		probeEntered := make(chan struct{}, 1)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/models" {
				w.WriteHeader(http.StatusOK)
				return
			}
			select {
			case probeEntered <- struct{}{}:
			default:
			}
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
			time.Sleep(15 * time.Millisecond)
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"OK"}}]}`)
		}))
		defer server.Close()
		defer releaseGate()

		fake := newFakeTool(t)
		fake.write("status.json", status(model(testModel, "idle")))
		loadedStatus, _ := json.Marshal(status(loadedModelWithConcurrency(server.URL, "llamacpp", 2)))
		fake.script("load", fakeScript{
			Lines: []fakeLine{
				{Line: progressLine(testModel, "load", 0, 2)},
				{Line: resultLine(testModel)},
			},
			StatusAfter: loadedStatus,
		})
		record := &recorder{}
		library := newProbeTestLibrary(t, fake, t.TempDir(), record)

		done := make(chan error, 1)
		go func() {
			done <- library.EnsureLoaded(context.Background(), testPiModel)
		}()

		<-probeEntered
		waitFor(t, "probing snapshot after load finished", func() bool {
			row := modelState(record.last(), testModel)
			return row != nil && row.State == "loading" && row.ConcurrencyProbing != nil && *row.ConcurrencyProbing
		})
		select {
		case err := <-done:
			t.Fatalf("EnsureLoaded returned %v while probing was active", err)
		case <-time.After(50 * time.Millisecond):
		}

		releaseGate()
		if err := <-done; err != nil {
			t.Fatalf("EnsureLoaded returned %v", err)
		}
		waitFor(t, "loaded snapshot with detected concurrency", func() bool {
			row := modelState(record.last(), testModel)
			return row != nil && row.State == "loaded" && row.ConcurrencyProbing == nil && row.Concurrency != nil && *row.Concurrency == 2
		})
	})
}

func TestConcurrencyProbeCappedDeadlineBelowThresholdIsUnmeasured(t *testing.T) {
	for _, tc := range []struct {
		name      string
		fastCalls int32
	}{
		{name: "second parallel request hits capped deadline", fastCalls: 2},
		{name: "both parallel requests hit capped deadline", fastCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := newTestClock(time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC))
			var completions atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/models":
					w.WriteHeader(http.StatusOK)
				case "/v1/chat/completions":
					_, _ = io.Copy(io.Discard, r.Body)
					n := completions.Add(1)
					if n == 1 {
						clock.Advance(80 * time.Millisecond)
						_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"OK"}}]}`)
						return
					}
					if n <= tc.fastCalls {
						_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"OK"}}]}`)
						return
					}
					select {
					case <-r.Context().Done():
					case <-time.After(time.Second):
						_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"OK"}}]}`)
					}
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			defer server.CloseClientConnections()

			prober := newConcurrencyProber("", "")
			prober.now = clock.Now
			prober.cfg.promptWords = 8
			prober.cfg.baselineTimeout = 110 * time.Millisecond
			prober.cfg.maxSlowdownRatio = 1.6
			prober.cfg.noiseAllowance = 5 * time.Millisecond
			prober.cfg.minOverheadMargin = 10 * time.Millisecond

			detected, measured := prober.probe(context.Background(), testModel, server.URL+"/v1", 4)
			if detected != 0 || measured {
				t.Fatalf("probe = (%d, %t), want (0, false)", detected, measured)
			}
		})
	}
}

func TestLibraryProbeTimeoutNotCachedAndRetriesOnReload(t *testing.T) {
	var shouldTimeout atomic.Bool
	shouldTimeout.Store(true)
	var chatCalls atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.WriteHeader(http.StatusOK)
		case "/v1/chat/completions":
			_, _ = io.Copy(io.Discard, r.Body)
			chatCalls.Add(1)
			if shouldTimeout.Load() {
				select {
				case <-r.Context().Done():
				case <-time.After(2 * time.Second):
				}
				return
			}
			time.Sleep(15 * time.Millisecond)
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"OK"}}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	defer server.CloseClientConnections()

	fake := newFakeTool(t)
	fake.write("status.json", status(loadedModelWithConcurrency(server.URL, "llamacpp", 4)))
	cacheDir := t.TempDir()
	record := &recorder{}
	library := newProbeTestLibrary(t, fake, cacheDir, record)
	library.progressInterval = time.Hour
	library.prober.cfg.baselineTimeout = 50 * time.Millisecond

	first := library.Refresh(context.Background())
	probingRow := modelState(first, testModel)
	if probingRow == nil || probingRow.State != "loading" || probingRow.ConcurrencyProbing == nil || !*probingRow.ConcurrencyProbing {
		t.Fatalf("first snapshot row = %+v, want concurrency_probing", probingRow)
	}

	if err := library.EnsureLoaded(context.Background(), testPiModel); err != nil {
		t.Fatalf("EnsureLoaded after timeout returned %v", err)
	}
	waitFor(t, "loaded snapshot with nil concurrency after timeout", func() bool {
		m := modelState(record.last(), testModel)
		return m != nil && m.State == "loaded" && m.ConcurrencyProbing == nil && m.Concurrency == nil
	})
	cachePath := filepath.Join(cacheDir, concurrencyProbeFileName)
	if _, err := os.Stat(cachePath); !os.IsNotExist(err) {
		t.Fatalf("expected no probe cache file after transient timeout, stat err = %v", err)
	}

	callsAfterTimeout := chatCalls.Load()
	stillUnmeasured := library.Refresh(context.Background())
	if row := modelState(stillUnmeasured, testModel); row == nil || row.State != "loaded" || row.Concurrency != nil {
		t.Fatalf("repeat refresh row = %+v, want loaded with nil concurrency", row)
	}
	if chatCalls.Load() != callsAfterTimeout {
		t.Fatalf("repeat refresh triggered %d unexpected HTTP probe calls", chatCalls.Load()-callsAfterTimeout)
	}

	// Unload then reload once the server is healthy: probe runs again and caches 2.
	shouldTimeout.Store(false)
	idleStatus, _ := json.Marshal(status(model(testModel, "idle")))
	fake.script("unload", fakeScript{
		Lines:       []fakeLine{{Line: resultLine(testModel)}},
		StatusAfter: idleStatus,
	})
	if refusal, answered := library.Act(context.Background(), Action{Name: ActionUnload, Model: testModel}, soon()); !answered || refusal != nil {
		t.Fatalf("unload answered=%t refusal=%+v", answered, refusal)
	}

	loadedStatus, _ := json.Marshal(status(loadedModelWithConcurrency(server.URL, "llamacpp", 4)))
	fake.script("load", fakeScript{
		Lines: []fakeLine{
			{Line: progressLine(testModel, "load", 0, 2)},
			{Line: resultLine(testModel)},
		},
		StatusAfter: loadedStatus,
	})
	if refusal, answered := library.Act(context.Background(), Action{Name: ActionLoad, Model: testModel}, soon()); !answered || refusal != nil {
		t.Fatalf("load answered=%t refusal=%+v", answered, refusal)
	}

	waitFor(t, "loaded snapshot with measured concurrency 4 after reload", func() bool {
		m := modelState(record.last(), testModel)
		return m != nil && m.State == "loaded" && m.ConcurrencyProbing == nil && m.Concurrency != nil && *m.Concurrency == 4
	})
	if _, err := os.Stat(cachePath); err != nil {
		t.Fatalf("expected probe cache file after measured reload: %v", err)
	}
}

func TestLibraryCapsConcurrencyOnEightGiBDiscreteGPU(t *testing.T) {
	newEightGiBServer := func(t *testing.T, calls *atomic.Int32) *httptest.Server {
		t.Helper()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			switch r.URL.Path {
			case "/v1/models":
				w.WriteHeader(http.StatusOK)
			case "/v1/chat/completions":
				_, _ = io.Copy(io.Discard, r.Body)
				time.Sleep(15 * time.Millisecond)
				_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"OK"}}]}`)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(server.Close)
		return server
	}

	withGPUBytes := func(doc map[string]any, totalBytes uint64, includePool bool) map[string]any {
		host := doc["host"].(map[string]any)
		host["gpus"] = []any{
			map[string]any{"index": 0, "uuid": "GPU-1", "name": "RTX 5060", "total_bytes": totalBytes, "free_bytes": totalBytes - (1 << 30)},
		}
		if includePool {
			doc["pools"] = []any{
				map[string]any{"id": "gpu:0", "total_bytes": totalBytes, "used_bytes": 0, "holders": []any{}},
			}
		} else {
			doc["pools"] = []any{}
		}
		return doc
	}

	for _, tc := range []struct {
		name        string
		totalBytes  uint64
		state       string
		concurrency any
		includePool bool
		seedCache   bool
	}{
		{name: "exact 8 GiB loaded configured 2", totalBytes: 8 << 30, state: "loaded", concurrency: 2, includePool: true},
		{name: "real 8 GB WDDM card loaded configured 2", totalBytes: 8546942976, state: "loaded", concurrency: 2, includePool: true},
		{name: "overrides cached detected=2 on 8 GiB", totalBytes: 8 << 30, state: "loaded", concurrency: 2, includePool: true, seedCache: true},
		{name: "loaded nil concurrency on 8 GiB", totalBytes: 8 << 30, state: "loaded", concurrency: nil, includePool: true},
		{name: "idle configured 2 capped on 8 GiB", totalBytes: 8 << 30, state: "idle", concurrency: 2, includePool: true},
		{name: "falls back to Host.Gpus when pool omitted", totalBytes: 8 << 30, state: "loaded", concurrency: 2, includePool: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var httpCalls atomic.Int32
			server := newEightGiBServer(t, &httpCalls)
			fake := newFakeTool(t)

			var m map[string]any
			if tc.state == "loaded" {
				m = loadedModelWithConcurrency(server.URL, "polystrata", tc.concurrency)
			} else {
				m = model(testModel, "idle")
				m["engine"] = "polystrata"
				if tc.concurrency != nil {
					m["concurrency"] = tc.concurrency
				}
			}
			fake.write("status.json", withGPUBytes(status(m), tc.totalBytes, tc.includePool))

			cacheDir := t.TempDir()
			if tc.seedCache {
				fp := probeFingerprintFor("0.9.0", wire.LocalModel{
					ID:            testModel,
					Engine:        "polystrata",
					EngineLabel:   "llama.cpp b11370",
					Pool:          "gpu:0",
					ContextTokens: 32768,
					Concurrency:   uint64Ptr(2),
				})
				newProbeCache(cacheDir).put(fp, 2, time.Unix(1700000000, 0).UTC())
			}

			record := &recorder{}
			library := newProbeTestLibrary(t, fake, cacheDir, record)
			library.progressInterval = time.Hour

			snap := library.Refresh(context.Background())
			row := modelState(snap, testModel)
			if row == nil || row.State != tc.state || row.ConcurrencyProbing != nil {
				t.Fatalf("row = %+v, want state=%s and nil concurrency_probing", row, tc.state)
			}
			if row.Concurrency == nil || *row.Concurrency != 1 {
				t.Fatalf("Concurrency = %v, want 1", row.Concurrency)
			}
			if httpCalls.Load() != 0 {
				t.Fatalf("httpCalls = %d, want 0", httpCalls.Load())
			}
			if !tc.seedCache {
				if _, err := os.Stat(filepath.Join(cacheDir, concurrencyProbeFileName)); !os.IsNotExist(err) {
					t.Fatalf("expected no probe cache file on <=8 GiB GPU, stat err = %v", err)
				}
			}
		})
	}

	t.Run("zero pool TotalBytes falls back to Host.Gpus", func(t *testing.T) {
		snap := wire.LocalModelsSnapshot{
			Available: true,
			Host: &wire.LocalModelHost{
				Gpus: []wire.LocalModelGpu{{Index: 0, Name: "RTX 5060", TotalBytes: 8 << 30}},
			},
			Pools: []wire.LocalModelPool{{ID: "gpu:0", Kind: "gpu", GpuIndex: uint64Ptr(0), TotalBytes: 0}},
			Models: []wire.LocalModel{
				{ID: testModel, Fit: "gpu", Pool: "gpu:0", State: "loaded", Concurrency: uint64Ptr(2)},
			},
		}
		(&Library{}).reconcileProbes(&snap)
		if snap.Models[0].Concurrency == nil || *snap.Models[0].Concurrency != 1 {
			t.Fatalf("Concurrency = %v, want 1", snap.Models[0].Concurrency)
		}
	})

	t.Run("12 GiB discrete GPU is not capped and probes normally", func(t *testing.T) {
		var httpCalls atomic.Int32
		server := newEightGiBServer(t, &httpCalls)
		fake := newFakeTool(t)
		m := loadedModelWithConcurrency(server.URL, "polystrata", 2)
		fake.write("status.json", withGPUBytes(status(m), 12<<30, true))

		record := &recorder{}
		library := newProbeTestLibrary(t, fake, t.TempDir(), record)
		library.progressInterval = time.Hour

		first := library.Refresh(context.Background())
		if row := modelState(first, testModel); row == nil || row.ConcurrencyProbing == nil || !*row.ConcurrencyProbing {
			t.Fatalf("expected probing on 12 GiB GPU, got %+v", row)
		}
		waitFor(t, "12 GiB GPU probe finishes at 2", func() bool {
			row := modelState(record.last(), testModel)
			return row != nil && row.State == "loaded" && row.Concurrency != nil && *row.Concurrency == 2
		})
		if httpCalls.Load() == 0 {
			t.Fatal("expected HTTP probe calls on 12 GiB GPU")
		}
	})

	t.Run("multi-GPU caps only 8 GiB pool and probes 24 GiB pool", func(t *testing.T) {
		var httpCalls atomic.Int32
		server := newEightGiBServer(t, &httpCalls)
		fake := newFakeTool(t)

		smallModel := loadedModelWithConcurrency(server.URL, "polystrata", 2)
		smallModel["id"] = "small-gpu-model:Q4_K_M"
		smallModel["pool"] = "gpu:0"

		largeModel := loadedModelWithConcurrency(server.URL, "polystrata", 2)
		largeModel["id"] = "large-gpu-model:Q4_K_M"
		largeModel["pool"] = "gpu:1"

		doc := status(smallModel, largeModel)
		doc["host"].(map[string]any)["gpus"] = []any{
			map[string]any{"index": 0, "uuid": "GPU-0", "name": "RTX 5060", "total_bytes": 8 << 30, "free_bytes": 7 << 30},
			map[string]any{"index": 1, "uuid": "GPU-1", "name": "RTX 4090", "total_bytes": 24 << 30, "free_bytes": 20 << 30},
		}
		doc["pools"] = []any{
			map[string]any{"id": "gpu:0", "total_bytes": 8 << 30, "used_bytes": 0, "holders": []any{}},
			map[string]any{"id": "gpu:1", "total_bytes": 24 << 30, "used_bytes": 0, "holders": []any{}},
		}
		fake.write("status.json", doc)

		record := &recorder{}
		library := newProbeTestLibrary(t, fake, t.TempDir(), record)
		library.progressInterval = time.Hour

		library.Refresh(context.Background())
		waitFor(t, "multi-GPU probes complete cleanly", func() bool {
			snap := record.last()
			small := modelState(snap, "small-gpu-model:Q4_K_M")
			large := modelState(snap, "large-gpu-model:Q4_K_M")
			return small != nil && small.State == "loaded" && small.Concurrency != nil && *small.Concurrency == 1 &&
				large != nil && large.State == "loaded" && large.Concurrency != nil && *large.Concurrency == 2
		})
	})

	t.Run("unified 8 GiB pool is not capped", func(t *testing.T) {
		var httpCalls atomic.Int32
		server := newEightGiBServer(t, &httpCalls)
		fake := newFakeTool(t)

		m := loadedModelWithConcurrency(server.URL, "polystrata", 2)
		m["fit"] = "unified"
		m["pool"] = "unified"
		doc := status(m)
		doc["host"].(map[string]any)["gpus"] = []any{}
		doc["pools"] = []any{
			map[string]any{"id": "unified", "total_bytes": 8 << 30, "used_bytes": 0, "holders": []any{}},
		}
		fake.write("status.json", doc)

		record := &recorder{}
		library := newProbeTestLibrary(t, fake, t.TempDir(), record)
		library.progressInterval = time.Hour

		first := library.Refresh(context.Background())
		if row := modelState(first, testModel); row == nil || row.ConcurrencyProbing == nil || !*row.ConcurrencyProbing {
			t.Fatalf("expected probing on unified pool, got %+v", row)
		}
		waitFor(t, "unified pool probe finishes at 2", func() bool {
			row := modelState(record.last(), testModel)
			return row != nil && row.State == "loaded" && row.Concurrency != nil && *row.Concurrency == 2
		})
		if httpCalls.Load() == 0 {
			t.Fatal("expected HTTP probe calls on unified pool")
		}
	})
}

func TestProbeFingerprintTracksEffectivePosture(t *testing.T) {
	idle := wire.LocalModel{
		ID:            testModel,
		Engine:        "llamacpp",
		EngineLabel:   "llama.cpp",
		Pool:          "gpu",
		State:         "idle",
		ContextTokens: 131072,
		EffectivePosture: &wire.LocalModelPosture{
			ContextTokens: 16384,
			Slots:         2,
			KvCacheQuant:  "q8_0",
		},
	}
	idleFP := probeFingerprintFor("1.0.0", idle)
	if idleFP.ContextTokens != 131072 || idleFP.EffectiveSlots != 0 || idleFP.KvCacheQuant != "" {
		t.Fatalf("idle fingerprint leaked effective posture: %+v", idleFP)
	}

	loadedBase := idle
	loadedBase.State = "loaded"
	baseFP := probeFingerprintFor("1.0.0", loadedBase)
	if baseFP.ContextTokens != 16384 || baseFP.EffectiveSlots != 2 || baseFP.KvCacheQuant != "q8_0" {
		t.Fatalf("loaded base fingerprint = %+v", baseFP)
	}

	loadedLargerWindow := loadedBase
	loadedLargerWindow.EffectivePosture = &wire.LocalModelPosture{
		ContextTokens: 32768,
		Slots:         2,
		KvCacheQuant:  "q8_0",
	}
	if fp := probeFingerprintFor("1.0.0", loadedLargerWindow); fp == baseFP {
		t.Fatalf("expected different fingerprint when effective context_tokens changed")
	}

	loadedMoreSlots := loadedBase
	loadedMoreSlots.EffectivePosture = &wire.LocalModelPosture{
		ContextTokens: 16384,
		Slots:         4,
		KvCacheQuant:  "q8_0",
	}
	if fp := probeFingerprintFor("1.0.0", loadedMoreSlots); fp == baseFP {
		t.Fatalf("expected different fingerprint when effective slots changed")
	}

	loadedDiffQuant := loadedBase
	loadedDiffQuant.EffectivePosture = &wire.LocalModelPosture{
		ContextTokens: 16384,
		Slots:         2,
		KvCacheQuant:  "q4_0",
	}
	if fp := probeFingerprintFor("1.0.0", loadedDiffQuant); fp == baseFP {
		t.Fatalf("expected different fingerprint when kv_cache_quant changed")
	}
}

func TestLibraryEffectivePostureSlotsBoundsConcurrency(t *testing.T) {
	t.Run("bounds loaded concurrency without prober", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			state       string
			pool        string
			gpuBytes    uint64
			concurrency *uint64
			posture     *wire.LocalModelPosture
			want        *uint64
		}{
			{
				name:        "loaded clamps configured concurrency above slots",
				state:       "loaded",
				concurrency: uint64Ptr(4),
				posture:     &wire.LocalModelPosture{ContextTokens: 16384, Slots: 2, KvCacheQuant: "q8_0"},
				want:        uint64Ptr(2),
			},
			{
				name:        "loaded keeps configured concurrency below slots",
				state:       "loaded",
				concurrency: uint64Ptr(2),
				posture:     &wire.LocalModelPosture{ContextTokens: 16384, Slots: 4, KvCacheQuant: "q8_0"},
				want:        uint64Ptr(2),
			},
			{
				name:        "loaded preserves nil concurrency with multiple slots",
				state:       "loaded",
				concurrency: nil,
				posture:     &wire.LocalModelPosture{ContextTokens: 16384, Slots: 4, KvCacheQuant: "q8_0"},
				want:        nil,
			},
			{
				name:        "loaded with one slot caps configured concurrency to 1",
				state:       "loaded",
				concurrency: uint64Ptr(4),
				posture:     &wire.LocalModelPosture{ContextTokens: 16384, Slots: 1, KvCacheQuant: "q8_0"},
				want:        uint64Ptr(1),
			},
			{
				name:        "loaded with one slot reports 1 when concurrency is nil",
				state:       "loaded",
				concurrency: nil,
				posture:     &wire.LocalModelPosture{ContextTokens: 16384, Slots: 1, KvCacheQuant: "q8_0"},
				want:        uint64Ptr(1),
			},
			{
				name:        "loaded ignores zero slots in unsanitized posture",
				state:       "loaded",
				concurrency: uint64Ptr(4),
				posture:     &wire.LocalModelPosture{ContextTokens: 16384, Slots: 0},
				want:        uint64Ptr(4),
			},
			{
				name:        "idle ignores unsanitized posture",
				state:       "idle",
				concurrency: uint64Ptr(4),
				posture:     &wire.LocalModelPosture{ContextTokens: 16384, Slots: 1},
				want:        uint64Ptr(4),
			},
			{
				name:        "8 GiB discrete GPU cap wins over multi-slot posture",
				state:       "loaded",
				pool:        "gpu:0",
				gpuBytes:    8 << 30,
				concurrency: uint64Ptr(4),
				posture:     &wire.LocalModelPosture{ContextTokens: 16384, Slots: 4, KvCacheQuant: "q8_0"},
				want:        uint64Ptr(1),
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				pool := tc.pool
				if pool == "" {
					pool = "gpu:0"
				}
				gpuBytes := tc.gpuBytes
				if gpuBytes == 0 {
					gpuBytes = 24 << 30
				}
				snap := wire.LocalModelsSnapshot{
					Available: true,
					Pools: []wire.LocalModelPool{
						{ID: pool, Kind: "gpu", GpuIndex: uint64Ptr(0), TotalBytes: gpuBytes},
					},
					Models: []wire.LocalModel{
						{
							ID:               testModel,
							Fit:              "gpu",
							Pool:             pool,
							State:            tc.state,
							Concurrency:      tc.concurrency,
							EffectivePosture: tc.posture,
						},
					},
				}
				(&Library{}).reconcileProbes(&snap)
				got := snap.Models[0]
				if got.State != tc.state || got.ConcurrencyProbing != nil {
					t.Fatalf("model = %+v, want state=%s and nil concurrency_probing", got, tc.state)
				}
				if (got.Concurrency == nil) != (tc.want == nil) || (tc.want != nil && *got.Concurrency != *tc.want) {
					t.Fatalf("Concurrency = %v, want %v", got.Concurrency, tc.want)
				}
			})
		}
	})

	newFastProbeServer := func(t *testing.T, calls *atomic.Int32) *httptest.Server {
		t.Helper()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			switch r.URL.Path {
			case "/v1/models":
				w.WriteHeader(http.StatusOK)
			case "/v1/chat/completions":
				_, _ = io.Copy(io.Discard, r.Body)
				time.Sleep(15 * time.Millisecond)
				_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"OK"}}]}`)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(server.Close)
		return server
	}

	loadedWith := func(baseURL string, concurrency any, slots int) map[string]any {
		loaded := loadedModelWithConcurrency(baseURL, "llama.cpp", concurrency)
		loaded["effective_posture"] = map[string]any{
			"context_tokens": 16384, "slots": slots, "kv_cache_quant": "q8_0",
		}
		return loaded
	}

	t.Run("clamps before probing and reuses cache when configured matches slots", func(t *testing.T) {
		var httpCalls atomic.Int32
		server := newFastProbeServer(t, &httpCalls)

		fake := newFakeTool(t)
		fake.write("status.json", status(loadedWith(server.URL, 4, 2)))
		cacheDir := t.TempDir()
		record := &recorder{}
		library := newProbeTestLibrary(t, fake, cacheDir, record)
		library.progressInterval = time.Hour

		first := library.Refresh(context.Background())
		if row := modelState(first, testModel); row == nil || row.State != "loading" ||
			row.ConcurrencyProbing == nil || !*row.ConcurrencyProbing {
			t.Fatalf("first snapshot row = %+v, want concurrency_probing", row)
		}
		waitFor(t, "clamped probe finishes with detected=2", func() bool {
			row := modelState(record.last(), testModel)
			return row != nil && row.State == "loaded" && row.ConcurrencyProbing == nil &&
				row.Concurrency != nil && *row.Concurrency == 2
		})

		expectedFP := probeFingerprintFor("0.9.0", wire.LocalModel{
			ID:            testModel,
			Engine:        "llama.cpp",
			EngineLabel:   "llama.cpp b11370",
			Pool:          "gpu:0",
			ContextTokens: 32768,
			State:         "loaded",
			Concurrency:   uint64Ptr(2),
			EffectivePosture: &wire.LocalModelPosture{
				ContextTokens: 16384,
				Slots:         2,
				KvCacheQuant:  "q8_0",
			},
		})
		if expectedFP.ConfiguredConcurrency != 2 || expectedFP.EffectiveSlots != 2 {
			t.Fatalf("expectedFP = %+v, want ConfiguredConcurrency=2 EffectiveSlots=2", expectedFP)
		}
		if detected, ok := newProbeCache(cacheDir).get(expectedFP); !ok || detected != 2 {
			t.Fatalf("cache.get(clamped fp) = (%d, %t), want (2, true)", detected, ok)
		}

		callsAfterProbe := httpCalls.Load()
		if callsAfterProbe == 0 {
			t.Fatal("expected HTTP probe calls for initial clamped load")
		}

		// A later report with concurrency already equal to slots hits the same
		// cache entry with zero additional HTTP calls.
		fake.write("status.json", status(loadedWith(server.URL, 2, 2)))
		cachedSnap := library.Refresh(context.Background())
		row := modelState(cachedSnap, testModel)
		if row == nil || row.State != "loaded" || row.ConcurrencyProbing != nil ||
			row.Concurrency == nil || *row.Concurrency != 2 {
			t.Fatalf("cached row = %+v, want loaded with concurrency=2", row)
		}
		if httpCalls.Load() != callsAfterProbe {
			t.Fatalf("expected 0 HTTP calls on clamped cache hit, got %d", httpCalls.Load()-callsAfterProbe)
		}
	})

	t.Run("preserves multi-slot cache across single-slot degraded reload", func(t *testing.T) {
		var httpCalls atomic.Int32
		server := newFastProbeServer(t, &httpCalls)

		fake := newFakeTool(t)
		fake.write("status.json", status(loadedWith(server.URL, 4, 4)))
		cacheDir := t.TempDir()
		record := &recorder{}
		library := newProbeTestLibrary(t, fake, cacheDir, record)
		library.progressInterval = time.Hour

		library.Refresh(context.Background())
		waitFor(t, "initial 4-slot probe finishes with detected=4", func() bool {
			row := modelState(record.last(), testModel)
			return row != nil && row.State == "loaded" && row.ConcurrencyProbing == nil &&
				row.Concurrency != nil && *row.Concurrency == 4
		})
		callsAfterInitial := httpCalls.Load()
		if callsAfterInitial == 0 {
			t.Fatal("expected HTTP probe calls for initial 4-slot load")
		}

		fake.write("status.json", status(loadedWith(server.URL, 4, 1)))
		degradedSnap := library.Refresh(context.Background())
		degradedRow := modelState(degradedSnap, testModel)
		if degradedRow == nil || degradedRow.State != "loaded" || degradedRow.ConcurrencyProbing != nil ||
			degradedRow.Concurrency == nil || *degradedRow.Concurrency != 1 {
			t.Fatalf("degraded single-slot row = %+v, want loaded with concurrency=1", degradedRow)
		}
		if httpCalls.Load() != callsAfterInitial {
			t.Fatalf("expected 0 HTTP calls on single-slot reload, got %d", httpCalls.Load()-callsAfterInitial)
		}

		fake.write("status.json", status(loadedWith(server.URL, 4, 4)))
		restoredSnap := library.Refresh(context.Background())
		restoredRow := modelState(restoredSnap, testModel)
		if restoredRow == nil || restoredRow.State != "loaded" || restoredRow.ConcurrencyProbing != nil ||
			restoredRow.Concurrency == nil || *restoredRow.Concurrency != 4 {
			t.Fatalf("restored 4-slot row = %+v, want loaded with cached concurrency=4", restoredRow)
		}
		if httpCalls.Load() != callsAfterInitial {
			t.Fatalf("expected 0 HTTP calls after restoring 4-slot load, got %d", httpCalls.Load()-callsAfterInitial)
		}
	})

	t.Run("clamped probe failure stays unmeasured idempotently without reprobing", func(t *testing.T) {
		var chatCalls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/models" {
				w.WriteHeader(http.StatusOK)
				return
			}
			chatCalls.Add(1)
			http.Error(w, "boom", http.StatusInternalServerError)
		}))
		defer server.Close()

		fake := newFakeTool(t)
		fake.write("status.json", status(loadedWith(server.URL, 4, 2)))
		record := &recorder{}
		library := newProbeTestLibrary(t, fake, t.TempDir(), record)
		library.progressInterval = time.Hour

		library.Refresh(context.Background())
		waitFor(t, "failed clamped probe settles as loaded with nil concurrency", func() bool {
			row := modelState(record.last(), testModel)
			return row != nil && row.State == "loaded" && row.ConcurrencyProbing == nil && row.Concurrency == nil
		})
		callsAfterFailure := chatCalls.Load()
		if callsAfterFailure == 0 {
			t.Fatal("expected failed probe to issue at least one chat completions call")
		}

		repeat := library.Refresh(context.Background())
		row := modelState(repeat, testModel)
		if row == nil || row.State != "loaded" || row.ConcurrencyProbing != nil || row.Concurrency != nil {
			t.Fatalf("repeat refresh row = %+v, want loaded with nil concurrency", row)
		}
		if chatCalls.Load() != callsAfterFailure {
			t.Fatalf("repeat refresh triggered %d unexpected HTTP calls", chatCalls.Load()-callsAfterFailure)
		}
	})

	t.Run("reload reducing multi-slot count cancels active probe and probes new bound", func(t *testing.T) {
		firstStarted := make(chan struct{}, 1)
		firstCanceled := make(chan struct{})
		var cancelOnce sync.Once
		var blockFirst atomic.Bool
		blockFirst.Store(true)

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/models" {
				w.WriteHeader(http.StatusOK)
				return
			}
			_, _ = io.Copy(io.Discard, r.Body)
			if blockFirst.Load() {
				select {
				case firstStarted <- struct{}{}:
				default:
				}
				select {
				case <-r.Context().Done():
					cancelOnce.Do(func() { close(firstCanceled) })
				case <-time.After(5 * time.Second):
				}
				return
			}
			time.Sleep(15 * time.Millisecond)
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"OK"}}]}`)
		}))
		defer server.Close()
		defer server.CloseClientConnections()

		fake := newFakeTool(t)
		fake.write("status.json", status(loadedWith(server.URL, 4, 4)))
		cacheDir := t.TempDir()
		record := &recorder{}
		library := newProbeTestLibrary(t, fake, cacheDir, record)
		library.progressInterval = time.Hour

		first := library.Refresh(context.Background())
		if row := modelState(first, testModel); row == nil || row.ConcurrencyProbing == nil || !*row.ConcurrencyProbing {
			t.Fatalf("first snapshot row = %+v, want concurrency_probing", row)
		}
		<-firstStarted

		blockFirst.Store(false)
		fake.write("status.json", status(loadedWith(server.URL, 4, 2)))
		second := library.Refresh(context.Background())
		if row := modelState(second, testModel); row == nil || row.ConcurrencyProbing == nil || !*row.ConcurrencyProbing {
			t.Fatalf("second snapshot row = %+v, want concurrency_probing for reduced slots", row)
		}
		select {
		case <-firstCanceled:
		case <-time.After(2 * time.Second):
			t.Fatal("expected reducing effective slots from 4 to 2 to cancel the 4-slot probe")
		}
		waitFor(t, "2-slot probe finishes cleanly", func() bool {
			row := modelState(record.last(), testModel)
			return row != nil && row.State == "loaded" && row.ConcurrencyProbing == nil &&
				row.Concurrency != nil && *row.Concurrency == 2
		})

		expectedFP := probeFingerprintFor("0.9.0", wire.LocalModel{
			ID:            testModel,
			Engine:        "llama.cpp",
			EngineLabel:   "llama.cpp b11370",
			Pool:          "gpu:0",
			ContextTokens: 32768,
			State:         "loaded",
			Concurrency:   uint64Ptr(2),
			EffectivePosture: &wire.LocalModelPosture{
				ContextTokens: 16384,
				Slots:         2,
				KvCacheQuant:  "q8_0",
			},
		})
		if detected, ok := newProbeCache(cacheDir).get(expectedFP); !ok || detected != 2 {
			t.Fatalf("cache.get(2-slot fp) = (%d, %t), want (2, true)", detected, ok)
		}
	})
}

func TestConcurrencyProbeMacOSUnifiedDualEngine(t *testing.T) {
	// Distinct engines on macOS unified memory produce distinct probe cache fingerprints.
	llamaModel := wire.LocalModel{
		ID:            "inkling-2-mini:UD-Q4_K_M",
		Engine:        "llama.cpp",
		EngineLabel:   "llama.cpp b12588 · Metal",
		Pool:          "unified",
		State:         "loaded",
		ContextTokens: 204800,
	}
	polyModel := wire.LocalModel{
		ID:            "inkling-2-mini-q4-poly:UD-Q4_K_XL",
		Engine:        "polystrata",
		EngineLabel:   "PolyStrata 0.2.20-poly.9 · Metal",
		Pool:          "unified",
		State:         "loaded",
		ContextTokens: 204800,
	}
	if probeFingerprintFor("0.1.0.dev104", llamaModel) == probeFingerprintFor("0.1.0.dev104", polyModel) {
		t.Fatal("expected llama.cpp and polystrata on unified pool to have distinct probe fingerprints")
	}

	// PolyStrata reporting concurrency=1 on macOS unified memory skips live probing with zero HTTP calls.
	var httpCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpCalls.Add(1)
		http.Error(w, "unexpected probe call", http.StatusInternalServerError)
	}))
	defer server.Close()

	fake := newFakeTool(t)
	mPoly := model("inkling-2-mini-q4-poly:UD-Q4_K_XL", "loaded")
	mPoly["engine"] = "polystrata"
	mPoly["engine_label"] = "PolyStrata 0.2.20-poly.9 · Metal"
	mPoly["fit"] = "unified"
	mPoly["pool"] = "unified"
	mPoly["concurrency"] = 1
	mPoly["endpoint"] = map[string]any{"base_url": server.URL + "/v1", "gateway_model": "Inkling-2-Mini"}

	doc := status(mPoly)
	doc["host"].(map[string]any)["platform"] = "darwin"
	doc["host"].(map[string]any)["arch"] = "arm64"
	doc["host"].(map[string]any)["gpus"] = []any{}
	doc["pools"] = []any{
		map[string]any{"id": "unified", "kind": "unified", "total_bytes": 50 << 30, "used_bytes": 26 << 30, "holders": []any{}},
	}
	fake.write("status.json", doc)

	record := &recorder{}
	library := newProbeTestLibrary(t, fake, t.TempDir(), record)
	library.progressInterval = time.Hour

	snap := library.Refresh(context.Background())
	row := modelState(snap, "inkling-2-mini-q4-poly:UD-Q4_K_XL")
	if row == nil || row.State != "loaded" || row.Concurrency == nil || *row.Concurrency != 1 || row.ConcurrencyProbing != nil {
		t.Fatalf("macOS unified polystrata concurrency=1 row = %+v, want loaded concurrency=1 without probing", row)
	}
	if httpCalls.Load() != 0 {
		t.Fatalf("httpCalls = %d, want 0 when polystrata reports concurrency=1", httpCalls.Load())
	}
}
