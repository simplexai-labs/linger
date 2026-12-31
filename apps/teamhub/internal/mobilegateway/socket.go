package mobilegateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/gorilla/websocket"
)

type socketHead struct {
	Path    string            `json:"path"`
	Headers map[string]string `json:"headers,omitempty"`
}

// voiceBridgePath is the real-time voice stream a phone may open.
const voiceBridgePath = "/v1/voice-bridge"

func (s *session) dispatchSocket(st *stream, raw []byte) {
	defer st.finish()
	var head socketHead
	if err := json.Unmarshal(raw, &head); err != nil {
		_ = s.emitUrgentJSON(st.ctx, frameReset, st.id, resetPayload{Code: "NOT_FOUND"})
		return
	}
	if head.Path == voiceBridgePath {
		s.dispatchVoiceSocket(st)
		return
	}
	if roomID, ok := parsePrivilegedTunnelRoomID(head.Path); ok {
		s.dispatchPrivilegedTunnel(st, roomID, head.Headers)
		return
	}
	_ = s.emitUrgentJSON(st.ctx, frameReset, st.id, resetPayload{Code: "NOT_FOUND"})
}

func (s *session) dispatchVoiceSocket(st *stream) {
	if s.gateway.voiceBridgeURL == "" {
		_ = s.emitUrgentJSON(st.ctx, frameReset, st.id, resetPayload{Code: "VOICE_UNAVAILABLE"})
		return
	}
	header := http.Header{}
	header.Set("Authorization", "Bearer "+s.gateway.voiceBridgeToken)
	header.Set("X-Linger-Phone-Id", s.currentPhone().ID)
	dialer := websocket.Dialer{HandshakeTimeout: handshakeTimeout}
	conn, response, err := dialer.DialContext(st.ctx, s.gateway.voiceBridgeURL, header)
	if response != nil && response.Body != nil {
		_ = response.Body.Close()
	}
	if err != nil {
		s.logger.Warn("mobile.voice_bridge_unreachable", "error", err)
		_ = s.emitUrgentJSON(st.ctx, frameReset, st.id, resetPayload{Code: "VOICE_UNAVAILABLE"})
		return
	}
	defer conn.Close()
	conn.SetReadLimit(maxFramePayload)
	switched, _ := json.Marshal(responseHead{Status: http.StatusSwitchingProtocols, Headers: map[string][]string{}})
	if err := s.emitUrgent(st.ctx, frameResponse, st.id, switched); err != nil {
		return
	}

	ctx, cancel := context.WithCancel(st.ctx)
	defer cancel()

	bridgeDone := make(chan struct{})
	// Bridge to phone: forward every message until the bridge closes or the
	// stream is explicitly reset/aborted. The single exit path below emits
	// frameEnd once after this reader finishes.
	go func() {
		defer close(bridgeDone)
		defer cancel()
		for {
			kind, message, err := conn.ReadMessage()
			if err != nil {
				return
			}
			frameKind := frameData
			if kind == websocket.TextMessage {
				frameKind = frameText
			}
			if err := s.emitUrgent(st.ctx, frameKind, st.id, message); err != nil {
				return
			}
		}
	}()

	// Stop the bridge and wake st.next() on normal exit without calling
	// st.abort (which cancels st.ctx and purges queued outbound frames).
	closeDone := make(chan struct{})
	go func() {
		defer close(closeDone)
		<-ctx.Done()
		st.stopInput(context.Canceled)
		_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), deadline(writeTimeout))
		_ = conn.Close()
	}()

	// Phone to bridge.
	for {
		item, err := st.next()
		if err != nil {
			break
		}
		kind := websocket.BinaryMessage
		if item.kind == frameText {
			kind = websocket.TextMessage
		}
		_ = conn.SetWriteDeadline(deadline(writeTimeout))
		if err := conn.WriteMessage(kind, item.data); err != nil {
			break
		}
	}

	cancel()
	<-closeDone
	<-bridgeDone

	// Single exit path: emit exactly one frameEnd unless the stream was
	// explicitly reset or the session shut down (st.ctx cancelled). Waiting on
	// a full urgent queue observes st.ctx so a reset aborts immediately without
	// enqueuing a stale End after purgeStream.
	if st.ctx.Err() == nil {
		_ = s.emitUrgent(st.ctx, frameEnd, st.id, nil)
	}
}

func parsePrivilegedTunnelRoomID(path string) (string, bool) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) != 4 || parts[0] != "v0" || parts[1] != "rooms" || parts[2] == "" || parts[3] != "privileged-tunnel" {
		return "", false
	}
	return parts[2], true
}

func headerLookup(headers map[string]string, target string) string {
	for k, v := range headers {
		if strings.EqualFold(strings.TrimSpace(k), target) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func (s *session) emitSocketError(st *stream, status int, code, message string) {
	body, _ := json.Marshal(struct {
		Error struct {
			Code      string `json:"code"`
			Message   string `json:"message"`
			RequestID string `json:"request_id"`
		} `json:"error"`
	}{
		Error: struct {
			Code      string `json:"code"`
			Message   string `json:"message"`
			RequestID string `json:"request_id"`
		}{Code: code, Message: message},
	})
	_ = s.emitStreamJSON(st.ctx, st.id, frameResponse, responseHead{
		Status:  status,
		Headers: map[string][]string{"Content-Type": {"application/json"}},
	}, streamInteractive)
	_ = s.emitStream(st.ctx, st.id, frameData, body, streamInteractive)
	if st.ctx.Err() == nil {
		_ = s.emitStream(st.ctx, st.id, frameEnd, nil, streamInteractive)
	}
}

// dispatchPrivilegedTunnel authorizes the room/computer boundary and acts as an
// untrusted opaque binary relay between the paired phone and the local
// privileged helper. TeamHub has zero access to inner Noise_IK plaintext.
func (s *session) dispatchPrivilegedTunnel(st *stream, roomID string, headers map[string]string) {
	if s.gateway.privilegedTunnel == nil {
		s.emitSocketError(st, http.StatusNotFound, "NOT_AVAILABLE_ON_MOBILE", "Privileged tunnel is not enabled on this computer")
		return
	}
	computerID := headerLookup(headers, "X-Linger-Privileged-Computer-Id")
	if computerID == "" || len(computerID) > 64 {
		s.emitSocketError(st, http.StatusBadRequest, "INVALID_REQUEST", "X-Linger-Privileged-Computer-Id header is required")
		return
	}
	req := PrivilegedTunnelRequest{
		Phone:      s.currentPhone(),
		RoomID:     roomID,
		ComputerID: computerID,
		TakeoverID: headerLookup(headers, "X-Linger-Privileged-Takeover-Id"),
		Trigger:    headerLookup(headers, "X-Linger-Privileged-Trigger"),
	}
	conn, err := s.gateway.privilegedTunnel.OpenPrivilegedTunnel(st.ctx, req)
	if err != nil {
		var rej *PrivilegedTunnelRejection
		if errors.As(err, &rej) && rej.Status >= 400 && rej.Status < 600 {
			s.emitSocketError(st, rej.Status, rej.Code, rej.Message)
			return
		}
		s.logger.Warn("mobile.privileged_tunnel_open_failed", "room_id", roomID, "computer_id", computerID, "error", err)
		s.emitSocketError(st, http.StatusServiceUnavailable, "PRIVILEGED_HELPER_UNAVAILABLE", "Privileged remote helper is unavailable")
		return
	}
	defer conn.Close()

	if err := s.emitStreamJSON(st.ctx, st.id, frameResponse, responseHead{
		Status:  http.StatusSwitchingProtocols,
		Headers: map[string][]string{},
	}, streamInteractive); err != nil {
		return
	}

	ctx, cancel := context.WithCancel(st.ctx)
	defer cancel()

	helperDone := make(chan struct{})
	go func() {
		defer close(helperDone)
		defer cancel()
		buf := make([]byte, min(dataChunk, maxFramePayload))
		for {
			n, err := conn.Read(buf)
			if n > 0 {
				chunk := buf[:n]
				for len(chunk) > 0 {
					granted, winErr := st.reserveSendWindow(st.ctx, len(chunk))
					if winErr != nil {
						return
					}
					if emitErr := s.emitStream(st.ctx, st.id, frameData, chunk[:granted], streamInteractive); emitErr != nil {
						return
					}
					chunk = chunk[granted:]
				}
			}
			if err != nil {
				return
			}
		}
	}()

	closeDone := make(chan struct{})
	go func() {
		defer close(closeDone)
		<-ctx.Done()
		st.stopInput(context.Canceled)
		_ = conn.Close()
	}()

	for {
		item, err := st.next()
		if err != nil {
			break
		}
		if item.kind != frameData {
			break
		}
		if len(item.data) == 0 {
			continue
		}
		_ = conn.SetWriteDeadline(deadline(writeTimeout))
		if _, err := conn.Write(item.data); err != nil {
			break
		}
	}

	cancel()
	<-closeDone
	<-helperDone

	if st.ctx.Err() == nil {
		_ = s.emitStream(st.ctx, st.id, frameEnd, nil, streamInteractive)
	}
}
