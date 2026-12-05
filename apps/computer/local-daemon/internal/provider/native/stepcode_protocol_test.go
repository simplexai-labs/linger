package native

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestStepcodeServeDoesNotBlockOnReverseRequest(t *testing.T) {
	sequence := int64(1)
	request := stepcodeFrameBytes(t, stepcodeFrame{Kind: "request", ID: "permission-1", Method: "permission.request", Payload: jsonRaw(`{}`)})
	event := stepcodeFrameBytes(t, stepcodeFrame{Kind: "event", ID: "event-1", Method: "query.message", Sequence: &sequence, Payload: jsonRaw(`{}`)})
	requestStarted := make(chan struct{})
	releaseRequest := make(chan struct{})
	eventHandled := make(chan struct{})
	conn := newStepcodeConn(&bytes.Buffer{})
	conn.setHandle(func(frame stepcodeFrame) (json.RawMessage, error) {
		if frame.Kind == "request" {
			close(requestStarted)
			<-releaseRequest
			return jsonRaw(`{"behavior":"allow"}`), nil
		}
		close(eventHandled)
		return nil, nil
	})
	done := make(chan struct{})
	go func() {
		conn.serve(bytes.NewReader(append(request, event...)))
		close(done)
	}()
	select {
	case <-requestStarted:
	case <-time.After(time.Second):
		t.Fatal("reverse request was not dispatched")
	}
	select {
	case <-eventHandled:
	case <-time.After(time.Second):
		t.Fatal("stdout reader blocked behind the reverse request")
	}
	close(releaseRequest)
	if err := conn.waitHandlers(context.Background()); err != nil {
		t.Fatal(err)
	}
	<-done
}

func TestStepcodeAwaitReverseRequestsDrainsAfterCancellation(t *testing.T) {
	conn := newStepcodeConn(&bytes.Buffer{})
	conn.beginHandler()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	turn := &stepcodeTurn{proc: &stepcodeProcess{conn: conn}}
	done := make(chan Outcome, 1)
	go func() { done <- turn.awaitReverseRequests(ctx, Outcome{Status: statusCompleted}) }()
	select {
	case outcome := <-done:
		t.Fatalf("returned before permission handler drained: %+v", outcome)
	case <-time.After(20 * time.Millisecond):
	}
	conn.endHandler()
	select {
	case outcome := <-done:
		if outcome.Status != statusCompleted {
			t.Fatalf("drained outcome = %+v, want completed", outcome)
		}
	case <-time.After(time.Second):
		t.Fatal("permission handler drain did not finish")
	}
}

func TestStepcodeFrameRoundTrip(t *testing.T) {
	sequence := int64(7)
	frame := stepcodeFrame{Kind: "event", ID: "evt_7", Method: "query.message", Sequence: &sequence, Payload: jsonRaw(`{"queryId":"q_1"}`)}
	encoded, err := encodeStepcodeFrame(frame)
	if err != nil {
		t.Fatal(err)
	}
	if got := binary.BigEndian.Uint32(encoded[:4]); got != uint32(len(encoded)-4) {
		t.Fatalf("length prefix = %d, payload = %d", got, len(encoded)-4)
	}
	decoded, err := newStepcodeDecoder(bytes.NewReader(encoded)).next()
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Protocol != stepcodeProtocol || decoded.Version != 1 || decoded.ID != frame.ID || decoded.Method != frame.Method || *decoded.Sequence != sequence {
		t.Fatalf("decoded = %+v", decoded)
	}
}

func TestStepcodeDecoderRetainsSplitHeaderAndPayload(t *testing.T) {
	sequence := int64(0)
	encoded := stepcodeFrameBytes(t, stepcodeFrame{Kind: "event", ID: "evt_0", Method: "query.message", Sequence: &sequence, Payload: jsonRaw(`{"ok":true}`)})
	for split := 1; split < len(encoded); split++ {
		decoder := newStepcodeDecoder(bytes.NewReader(encoded[:split]))
		if _, err := decoder.next(); err == nil || !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("split %d: error = %v, want incomplete-frame error", split, err)
		}
	}
	decoder := newStepcodeDecoder(&stepcodeOneByteReader{data: encoded})
	frame, err := decoder.next()
	if err != nil || frame.ID != "evt_0" {
		t.Fatalf("one-byte reads: frame=%+v error=%v", frame, err)
	}
}

func TestStepcodeDecoderRejectsOversizedAndZeroFrames(t *testing.T) {
	for _, length := range []uint32{0, stepcodeMaxFrame + 1, ^uint32(0)} {
		_, err := newStepcodeDecoder(bytes.NewReader(stepcodeUint32(length))).next()
		if err == nil {
			t.Fatalf("length %d was accepted", length)
		}
	}
}

func TestStepcodeDecoderRejectsInvalidEnvelopes(t *testing.T) {
	sequence := int64(0)
	cases := []stepcodeFrame{
		{Kind: "event", ID: "evt_0", Method: "query.message", Payload: jsonRaw(`{}`)},
		{Kind: "event", ID: "evt_0", Sequence: &sequence, Payload: jsonRaw(`{}`)},
		{Kind: "response", ID: "res_1", ReplyTo: "req_1", Payload: jsonRaw(`{}`), Error: &stepcodeError{Code: "X", Message: "x"}},
		{Kind: "response", ID: "res_1", Payload: jsonRaw(`{}`)},
		{Kind: "request", ID: "req_1"},
		{Kind: "other", ID: "x"},
	}
	for _, frame := range cases {
		encoded, err := jsonMarshalFrame(frame)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := newStepcodeDecoder(bytes.NewReader(encoded)).next(); err == nil {
			t.Fatalf("invalid frame accepted: %+v", frame)
		}
	}
}

func TestStepcodeDecoderResponsePayloadErrorExclusivity(t *testing.T) {
	for _, test := range []struct {
		name    string
		payload json.RawMessage
		err     *stepcodeError
		valid   bool
	}{
		{name: "payload", payload: jsonRaw(`{"ok":true}`), valid: true},
		{name: "error", err: &stepcodeError{Code: "AUTHENTICATION_REQUIRED", Message: "sign in"}, valid: true},
		{name: "both", payload: jsonRaw(`{}`), err: &stepcodeError{Code: "X", Message: "x"}},
		{name: "neither"},
	} {
		t.Run(test.name, func(t *testing.T) {
			frame := stepcodeFrame{Kind: "response", ID: "res_1", ReplyTo: "req_1", Payload: test.payload, Error: test.err}
			encoded, err := encodeStepcodeFrame(frame)
			if err != nil {
				t.Fatal(err)
			}
			_, decodeErr := newStepcodeDecoder(bytes.NewReader(encoded)).next()
			if (decodeErr == nil) != test.valid {
				t.Fatalf("valid=%v error=%v", test.valid, decodeErr)
			}
		})
	}
}

func TestStepcodeConnCallRoutesReplyTo(t *testing.T) {
	var wire bytes.Buffer
	conn := newStepcodeConn(&wire)
	done := make(chan stepcodeResponse, 1)
	conn.mu.Lock()
	conn.pending["req_1"] = stepcodePending{method: "initialize", done: done}
	conn.mu.Unlock()
	responseBytes := stepcodeFrameBytes(t, stepcodeFrame{Kind: "response", ID: "res_1", ReplyTo: "req_1", Payload: jsonRaw(`{"selectedProtocol":1}`)})
	conn.serve(bytes.NewReader(responseBytes))
	select {
	case response := <-done:
		if response.err != nil || !bytes.Contains(response.payload, []byte(`"selectedProtocol":1`)) {
			t.Fatalf("response = %+v", response)
		}
	default:
		t.Fatalf("response was not routed: %v", conn.readError())
	}
	conn.mu.Lock()
	pending := len(conn.pending)
	conn.mu.Unlock()
	if pending != 0 {
		t.Fatalf("pending requests leaked: %d", pending)
	}
}

type stepcodeOneByteReader struct {
	data []byte
}

func (r *stepcodeOneByteReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	p[0] = r.data[0]
	r.data = r.data[1:]
	return 1, nil
}

func jsonRaw(value string) json.RawMessage { return json.RawMessage(value) }

func jsonMarshalFrame(frame stepcodeFrame) ([]byte, error) { return encodeStepcodeFrame(frame) }

func TestStepcodeConnRejectsEventSequenceGapDuplicateAndRewind(t *testing.T) {
	for _, test := range []struct {
		name      string
		sequences []int64
		wantError bool
	}{
		{name: "ordered", sequences: []int64{1, 2, 3}},
		{name: "duplicate", sequences: []int64{1, 1}, wantError: true},
		{name: "gap", sequences: []int64{1, 3}, wantError: true},
		{name: "rewind", sequences: []int64{2, 1}, wantError: true},
		{name: "zero start", sequences: []int64{0}, wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var wire bytes.Buffer
			for _, sequence := range test.sequences {
				frame := stepcodeFrame{Kind: "event", ID: "evt", Method: "query.message", Sequence: &sequence, Payload: jsonRaw(`{}`)}
				wire.Write(stepcodeFrameBytes(t, frame))
			}
			conn := newStepcodeConn(&wire)
			conn.serve(bytes.NewReader(wire.Bytes()))
			err := conn.readError()
			if test.wantError && (err == nil || !strings.Contains(err.Error(), "sequence")) {
				t.Fatalf("sequence error = %v", err)
			}
			if !test.wantError && err != nil && !errors.Is(err, io.EOF) {
				t.Fatalf("ordered sequence error = %v", err)
			}
		})
	}
}

func TestStepcodeConnEventSequenceSurvivesSplitFrames(t *testing.T) {
	var wire bytes.Buffer
	for _, sequence := range []int64{1, 2} {
		frame := stepcodeFrame{Kind: "event", ID: "evt", Method: "query.message", Sequence: &sequence, Payload: jsonRaw(`{"ok":true}`)}
		wire.Write(stepcodeFrameBytes(t, frame))
	}
	reader := &stepcodeOneByteReader{data: wire.Bytes()}
	conn := newStepcodeConn(&wire)
	conn.serve(reader)
	if err := conn.readError(); err != nil && !errors.Is(err, io.EOF) {
		t.Fatalf("split sequence error = %v", err)
	}
}

func TestStepcodeDecoderRejectsTrailingJSON(t *testing.T) {
	payload := []byte(`{"protocol":"step-agent-sdk","version":1,"kind":"request","id":"req_1","method":"initialize","payload":{}} {}`)
	encoded := append(stepcodeUint32(uint32(len(payload))), payload...)
	if _, err := newStepcodeDecoder(bytes.NewReader(encoded)).next(); err == nil {
		t.Fatal("trailing JSON was accepted")
	}
}

func TestStepcodeEnvironmentOverridesFullAccess(t *testing.T) {
	env := StepcodeEnvironment(map[string]string{
		"STEP_PERMISSION_PRESET": "full-access", "STEP_APPROVAL_MODE": "auto",
		"STEP_NON_INTERACTIVE_APPROVAL": "allow", "STEP_NON_INTERACTIVE_DENIAL": "continue", "STEP_AUTOPILOT": "1",
		"STEP_API_KEY": "fixture-secret",
	})
	want := map[string]string{
		"STEP_PERMISSION_PRESET": "ask", "STEP_APPROVAL_MODE": "confirm",
		"STEP_NON_INTERACTIVE_APPROVAL": "deny", "STEP_NON_INTERACTIVE_DENIAL": "terminate", "STEP_AUTOPILOT": "0",
		"STEP_API_KEY": "fixture-secret",
	}
	if !reflect.DeepEqual(env, want) {
		t.Fatalf("environment = %v, want %v", env, want)
	}
}
