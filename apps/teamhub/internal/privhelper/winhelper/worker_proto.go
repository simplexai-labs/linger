package winhelper

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/proto"
)

// Internal message types spoken over the SYSTEM-only Named Pipe
// (D:P(A;;GA;;;SY)) between Session 0 LingerRemoteHelperSvc.exe and Session-N
// LingerDesktopWorker.exe.
const (
	WorkerMsgFrame   byte = 0x01 // worker -> svc: 24B header + JPEG bytes
	WorkerMsgState   byte = 0x02 // worker -> svc: JSON proto.SessionStateEvent
	WorkerMsgPointer byte = 0x10 // svc -> worker: JSON proto.PointerEvent
	WorkerMsgKey     byte = 0x11 // svc -> worker: JSON proto.KeyEvent
	WorkerMsgText    byte = 0x12 // svc -> worker: JSON proto.TextInput
	WorkerMsgClose   byte = 0x1F // bidirectional: graceful stop
)

const maxWorkerPacketBytes = 8 << 20

// WriteWorkerPacket writes one 1B-type + 4B-length-BE + payload packet.
func WriteWorkerPacket(w io.Writer, kind byte, payload []byte) error {
	if len(payload) > maxWorkerPacketBytes {
		return errors.New("worker packet too large")
	}
	var hdr [5]byte
	hdr[0] = kind
	binary.BigEndian.PutUint32(hdr[1:5], uint32(len(payload)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(payload) == 0 {
		return nil
	}
	_, err := w.Write(payload)
	return err
}

// ReadWorkerPacket reads one packet from the SYSTEM-only worker pipe.
func ReadWorkerPacket(r io.Reader) (byte, []byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	n := int(binary.BigEndian.Uint32(hdr[1:5]))
	if n > maxWorkerPacketBytes {
		return 0, nil, errors.New("worker packet exceeds max size")
	}
	payload := make([]byte, n)
	if n > 0 {
		if _, err := io.ReadFull(r, payload); err != nil {
			return 0, nil, err
		}
	}
	return hdr[0], payload, nil
}

// WriteWorkerJSON marshals v and sends it as a worker pipe packet.
func WriteWorkerJSON(w io.Writer, kind byte, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	defer clear(raw)
	return WriteWorkerPacket(w, kind, raw)
}

// EncodeWorkerFrame packs a VideoFrameChunkHeader (without chunk split) + JPEG bytes.
func EncodeWorkerFrame(hdr proto.VideoFrameChunkHeader, jpegBytes []byte) []byte {
	out := make([]byte, proto.VideoChunkHeaderBytes+len(jpegBytes))
	binary.BigEndian.PutUint32(out[0:4], hdr.FrameID)
	binary.BigEndian.PutUint16(out[8:10], hdr.LogicalW)
	binary.BigEndian.PutUint16(out[10:12], hdr.LogicalH)
	binary.BigEndian.PutUint16(out[12:14], hdr.ScaleX100)
	out[14] = byte(hdr.Codec)
	out[15] = byte(hdr.Context)
	out[16] = hdr.Flags
	copy(out[proto.VideoChunkHeaderBytes:], jpegBytes)
	return out
}

// DecodeWorkerFrame unpacks a WorkerMsgFrame payload into header + JPEG bytes.
func DecodeWorkerFrame(payload []byte) (proto.VideoFrameChunkHeader, []byte, error) {
	if len(payload) <= proto.VideoChunkHeaderBytes {
		return proto.VideoFrameChunkHeader{}, nil, errors.New("short worker frame packet")
	}
	hdr := proto.VideoFrameChunkHeader{
		FrameID:   binary.BigEndian.Uint32(payload[0:4]),
		LogicalW:  binary.BigEndian.Uint16(payload[8:10]),
		LogicalH:  binary.BigEndian.Uint16(payload[10:12]),
		ScaleX100: binary.BigEndian.Uint16(payload[12:14]),
		Codec:     proto.VideoCodec(payload[14]),
		Context:   proto.DesktopContextCode(payload[15]),
		Flags:     payload[16],
	}
	return hdr, payload[proto.VideoChunkHeaderBytes:], nil
}
