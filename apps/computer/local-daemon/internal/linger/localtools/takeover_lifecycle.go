package localtools

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"
)

func (b *takeoverBridge) serveTakeoverCover(w http.ResponseWriter, r *http.Request) {
	var req takeoverCoverRequest
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req) != nil ||
		req.PhoneID == "" || req.SessionID == "" || req.RoomID == "" || req.ID == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	b.mu.Lock()
	h := b.current
	if h == nil || h.id != req.ID {
		b.mu.Unlock()
		w.WriteHeader(http.StatusGone)
		return
	}
	now := time.Now()
	if h.ctx != nil && (h.ctx.Err() != nil || !now.Before(h.expires)) {
		h.finish("expired")
		b.mu.Unlock()
		w.WriteHeader(http.StatusGone)
		return
	}
	if h.status != "pending" && h.status != "controlled" {
		b.mu.Unlock()
		w.WriteHeader(http.StatusGone)
		return
	}
	authorized := false
	for _, run := range req.Runs {
		if normalizeRunKey(run) == h.run {
			authorized = true
			break
		}
	}
	if !authorized {
		b.mu.Unlock()
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if len(h.coverJPEG) == 0 || h.coverWidth < 1 || h.coverHeight < 1 {
		b.mu.Unlock()
		w.WriteHeader(http.StatusNotFound)
		return
	}
	cover := h.coverJPEG
	width := h.coverWidth
	height := h.coverHeight
	etag := h.coverETag
	b.mu.Unlock()

	if etag != "" && etagMatches(req.IfNoneMatch, etag) {
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	if etag != "" {
		w.Header().Set("ETag", etag)
	}
	w.Header().Set("X-Frame-Width", strconv.Itoa(width))
	w.Header().Set("X-Frame-Height", strconv.Itoa(height))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(cover)
}
