package voicemedia

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/voicetranscription"
)

func TestTranscribeVoiceMessage(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is unavailable")
	}
	t.Setenv("TMPDIR", t.TempDir())
	service := New(nil, nil, &HLSMaterializer{ffmpeg: ffmpeg})
	local := SpeechDispatchConfig{Provider: "local"}
	if _, err := service.TranscribeVoiceMessage(t.Context(), local, strings.NewReader("")); !errors.Is(err, ErrTranscriptionUnavailable) {
		t.Fatalf("without a speech engine: %v", err)
	}
	var blocks []int
	var answer error
	service.SetLocalArchiveTranscriber(func(SpeechDispatchConfig) (voicetranscription.ArchiveTranscriber, bool) {
		return recoveryASRFunc(func(_ context.Context, pcm []byte) ([]voicetranscription.StreamingResult, error) {
			blocks = append(blocks, len(pcm)/32000)
			text := string(rune('a' + len(blocks) - 1))
			return []voicetranscription.StreamingResult{{Text: " " + text + " ", EndMS: 1000, Final: true}}, answer
		}), true
	})
	transcribe := func(recording []byte) (string, error) {
		blocks = nil
		return service.TranscribeVoiceMessage(t.Context(), local, bytes.NewReader(recording))
	}

	// WhatsApp records Opus in Ogg.
	path := filepath.Join(t.TempDir(), "voice.ogg")
	if output, err := exec.CommandContext(t.Context(), ffmpeg, "-loglevel", "error", "-f", "lavfi", "-i", "sine=duration=60",
		"-c:a", "opus", "-strict", "-2", path).CombinedOutput(); err != nil {
		t.Fatalf("create fixture: %v: %s", err, output)
	}
	voice, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if words, err := transcribe(voice); err != nil || words != "a b c" || len(blocks) != 3 {
		t.Fatalf("words=%q blocks=%v err=%v", words, blocks, err)
	}
	answer = voicetranscription.ErrProviderFailure
	if _, err := transcribe(voice); !errors.Is(err, voicetranscription.ErrProviderFailure) {
		t.Fatalf("provider failure = %v", err)
	}

	// A small file can hold hours of silence.
	path = filepath.Join(t.TempDir(), "silence.flac")
	if output, err := exec.CommandContext(t.Context(), ffmpeg, "-loglevel", "error", "-f", "lavfi", "-i", "anullsrc=r=8000:cl=mono:d=3600", path).CombinedOutput(); err != nil {
		t.Fatalf("create fixture: %v: %s", err, output)
	}
	silence, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer silence.Close()
	audio, err := service.materializer.(voiceMessageDecoder).decodeVoiceMessage(t.Context(), silence)
	if err != nil {
		t.Fatal(err)
	}
	info, err := audio.file.Stat()
	audio.close()
	if err != nil || info.Size() != int64(maxVoiceMessage/time.Second)*32000 {
		t.Fatalf("decoded %d bytes: %v", info.Size(), err)
	}

	// A playlist must not make ffmpeg open what it names.
	for name, recording := range map[string]string{
		"concat":   "ffconcat version 1.0\nfile " + path + "\n",
		"playlist": "#EXTM3U\n#EXT-X-TARGETDURATION:60\n#EXTINF:60,\n" + path + "\n#EXT-X-ENDLIST\n",
		"garbage":  "not audio",
	} {
		if words, err := transcribe([]byte(recording)); err == nil || len(blocks) != 0 {
			t.Errorf("%s: words=%q err=%v", name, words, err)
		}
	}
	if left, err := os.ReadDir(os.TempDir()); err != nil || len(left) != 0 {
		t.Errorf("left files behind: %v %v", left, err)
	}
}
