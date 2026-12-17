package localmodels

import (
	"context"
	"errors"
	"sync"
)

// All users of a ToolHandle reserve voice work before starting a request or child.
// A switch can close admission only when no request or child owns a reservation.
type voiceActivity struct {
	mu     sync.Mutex
	active int
	resume chan struct{}
}

func (h *ToolHandle) reserveVoice(ctx context.Context) (func(), error) {
	if h == nil {
		return func() {}, nil
	}
	v := &h.voice
	for {
		v.mu.Lock()
		resume := v.resume
		if resume == nil {
			v.active++
			v.mu.Unlock()
			return v.release, nil
		}
		v.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-resume:
		}
	}
}

// The action already owns a reservation when it hands off a child.
func (v *voiceActivity) retainChild() {
	v.mu.Lock()
	v.active++
	v.mu.Unlock()
}

func (v *voiceActivity) release() {
	v.mu.Lock()
	v.active--
	v.mu.Unlock()
}

func (v *voiceActivity) count() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.active
}

func (v *voiceActivity) pauseIfIdle() (func(), bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.active > 0 || v.resume != nil {
		return nil, false
	}
	v.resume = make(chan struct{})
	return func() {
		v.mu.Lock()
		close(v.resume)
		v.resume = nil
		v.mu.Unlock()
	}, true
}

func (u *KitUpdater) beginKitSwitch(ctx context.Context, gen uint64) (func(), error) {
	resume, idle := u.toolHandle.voice.pauseIfIdle()
	if !idle || u.speech.ActiveJobCount()+u.tts.ActiveJobCount() != 0 || detachedVoiceActive(u.stateDir) {
		if idle {
			resume()
		}
		return nil, &liveVerifyAbortError{code: "library_busy", err: errors.New("voice work started before activation")}
	}
	release, err := u.library.beginKitSwitch(ctx, gen)
	if err != nil {
		resume()
		return nil, err
	}
	return func() {
		release()
		resume()
	}, nil
}
