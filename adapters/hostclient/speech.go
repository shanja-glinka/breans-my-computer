package hostclient

import (
	"context"
	"errors"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/speechv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// speechTransport is what dictation needs of the signed client beyond [Transport]: a held call and a binary answer.
type speechTransport interface {
	Transport
	PostWithin(ctx context.Context, path, route string, timeout time.Duration, in, out any) error
	PostBytes(ctx context.Context, path, route string, in any, maxBytes int64) (data []byte, contentType string, err error)
}

// Speech implements [hostworker.SpeechLink] for one computer (D-225).
type Speech struct {
	http   speechTransport
	hostID string
}

var _ hostworker.SpeechLink = (*Speech)(nil)

// NewSpeech builds the dictation link of hostID.
func NewSpeech(http speechTransport, hostID string) *Speech {
	return &Speech{http: http, hostID: hostID}
}

// PollSpeech implements [hostworker.SpeechLink].
func (s *Speech) PollSpeech(ctx context.Context, body speechv1.PollBody) (speechv1.PollResponse, error) {
	var out speechv1.PollResponse
	err := s.http.PostWithin(ctx, speechv1.HostPath(s.hostID, "poll"), hostv1.RouteClass, time.Duration(body.WaitMs)*time.Millisecond+10*time.Second,
		speechv1.HostPollRequest{Header: wire.V1(), PollBody: body}, &out)
	return out, speechError(err)
}

// SpeechRecording implements [hostworker.SpeechLink].
func (s *Speech) SpeechRecording(ctx context.Context, lease speechv1.Lease) ([]byte, error) {
	sound, _, err := s.http.PostBytes(ctx, speechv1.HostPath(s.hostID, "recording"), hostv1.RouteClass, speechv1.HostRecordingRequest{Header: wire.V1(), Lease: lease}, speechv1.MaxRecordingBytes)
	return sound, speechError(err)
}

// AnswerSpeech implements [hostworker.SpeechLink].
func (s *Speech) AnswerSpeech(ctx context.Context, body speechv1.AnswerBody) error {
	var out speechv1.Ack
	return speechError(s.http.Post(ctx, speechv1.HostPath(s.hostID, "answer"), hostv1.RouteClass, speechv1.HostAnswerRequest{Header: wire.V1(), AnswerBody: body}, &out))
}

func speechError(err error) error {
	if wire.CodeOf(err) == wire.CodeNotFound {
		return errors.Join(hostworker.ErrSpeechGone, err)
	}
	return err
}
