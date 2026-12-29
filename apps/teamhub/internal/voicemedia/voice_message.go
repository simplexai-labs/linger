package voicemedia

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ErrTranscriptionUnavailable means the account has no working speech engine.
var ErrTranscriptionUnavailable = errors.New("speech transcription is not set up")

// A Computer stops an idle channel plugin after 45 seconds, and the channel
// receives nothing else while it waits for these words.
const voiceMessageTimeout = 40 * time.Second

// maxVoiceMessage is about the longest speech that fits into the 1 MiB that a
// channel plugin can attach. A file of silence that small can decode to
// gigabytes.
const maxVoiceMessage = 30 * time.Minute

type voiceMessageDecoder interface {
	decodeVoiceMessage(context.Context, io.Reader) (*recoveryAudio, error)
}

// TranscribeVoiceMessage returns the words of one short recording. It is empty
// when nobody speaks.
func (s *Service) TranscribeVoiceMessage(ctx context.Context, speech SpeechDispatchConfig, recording io.Reader) (string, error) {
	asr, blocks, concurrency, ready, err := s.resolveArchiveRecoveryForSpeech(ctx, speech)
	if err != nil {
		return "", err
	}
	decoder, ok := s.materializer.(voiceMessageDecoder)
	if !ready || !ok {
		return "", ErrTranscriptionUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, voiceMessageTimeout)
	defer cancel()
	audio, err := decoder.decodeVoiceMessage(ctx, recording)
	if err != nil {
		return "", err
	}
	defer audio.close()
	info, err := audio.file.Stat()
	if err != nil {
		return "", err
	}
	totalMS := info.Size() / 32
	// Blocks end at a pause. Without an overlap their words follow each other.
	blocks.overlapMS = 0
	var words []string
	err = runRecoveryBlockPipelineWithOptions(ctx, audio.file, 0, totalMS, concurrency, blocks,
		func(ctx context.Context, cursor, _ int64) (recoveryBlock, error) {
			return transcribeNextRecoveryBlockWithOptions(ctx, audio.file, asr, cursor, totalMS, blocks)
		},
		func(_ context.Context, block recoveryBlock) error {
			for _, segment := range block.Segments {
				if text := strings.TrimSpace(segment.Text); text != "" {
					words = append(words, text)
				}
			}
			return nil
		})
	if err != nil {
		return "", fmt.Errorf("transcribe voice message: %w", err)
	}
	return strings.Join(words, " "), nil
}

func (m *HLSMaterializer) decodeVoiceMessage(ctx context.Context, recording io.Reader) (_ *recoveryAudio, resultErr error) {
	directory, err := os.MkdirTemp("", ".voice-message-*")
	if err != nil {
		return nil, err
	}
	defer func() {
		if resultErr != nil {
			_ = os.RemoveAll(directory)
		}
	}()
	input := filepath.Join(directory, "source")
	file, err := os.OpenFile(input, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	_, err = io.Copy(file, recording)
	if err = errors.Join(err, file.Close()); err != nil {
		return nil, err
	}
	return m.decodeRecoveryAudio(ctx, directory, input, "-t", strconv.Itoa(int(maxVoiceMessage/time.Second)))
}
